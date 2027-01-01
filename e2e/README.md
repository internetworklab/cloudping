# Hub + mock WebRTC UA 端到端测试

真实 Linux NET_RAW agent＋旧 QUIC `/simpleping` 的独立部署验收（含环境、启动命令、地址类型、完整 CLI 输出和 Mongo 结果）见 `../docs/真实QUIC-Agent验收记录.md`，仅作历史协议部署证据；本文件以下主要描述可重复的现行自动化 E2E。

本目录验证持久化 Task 的最小垂直切片，不启动独立 Web 进程或浏览器，不执行真实 ICMP/TCP 网络探测，也不依赖公网 STUN/TURN。被测服务端是 `taskapi.Hub` 的真实 HTTP 与 Pion WebRTC 路由，测试公共入口统一挂载在 `/api`；`globalping hub` 必须配置可用的 `CLOUDPING_MONGODB_URI` 才能启动并挂载该 handler。测试默认使用进程内 `task.MemoryStore`，无环境变量、Docker 或外部 MongoDB 即可完整运行；显式设置 `CLOUDPING_TEST_MONGODB_URI` 时，同一套用例切换为真实 `taskmongo.Store`。mock executor 和可编程 probe runner 直接调用与生产 hub 相同的 Store、backhaul 与 executor 接口，因此测试重点是事件提交、订阅协议、访问适配器和恢复语义，而不是实际网络测量。

`dns_task_test.go` 是上述可编程 runner 的例外：它通过真实 `PingHandler`/`DNSPinger` 向 loopback 动态端口的本地 UDP DNS server 发查询，DNS wire 查询也只访问 loopback。

除 Pion mock UA 外，`task_cli_test.go` 还运行真实 `globalping cli` 命令实现：默认/强制 WebRTC DataChannel 优先，NDJSON 使用同一 Task 和游标回退。CLI 作为主动 offerer，client-side ICE servers 为空；生产 hub 使用公网 UDPMux host candidate，本目录则只使用 loopback candidate。测试不会把文档地址上的 mock 结果描述为真实网络测量。

## 拓扑

```text
Pion mock UA ── QUIC/WSS Trickle ICE ──> taskapi.Hub ── task.Store
     │  loopback ICE/DTLS/SCTP             │             ├─ 默认：MemoryStore（自包含）
     └──── ordered reliable DataChannel ───┘             └─ 可选：MongoDB replica set
```

- 两端显式启用 loopback candidate，并过滤掉所有非 loopback IP；mDNS 被禁用。
- Pion 自动使用临时 DTLS 证书，不需要仓库内保存证书或私钥。
- 默认后端是 `MemoryStore`，原 CLI E2E 不依赖 `CLOUDPING_TEST_MONGODB_URI`，也不会因未配置而跳过。
- 真实 Mongo 测试由 `run-mongodb.sh` 临时下载固定版本的官方 `mongod`，校验 SHA-256 后仅解压可执行文件，不依赖 Docker 或 `mongosh`。
- 临时 mongod 在独立 `mktemp` 目录中创建 dbpath 和日志，以 `127.0.0.1` 的随机空闲端口启动单节点 replica set；测试结束、失败或收到信号时都停止进程并删除临时目录。每个用例另使用独立随机数据库并在结束时删除，不接触生产数据库。
- 早期 CLI/Task 用例以测试 subject 中间件提供稳定 owner；Hub MCP 全链路验收使用真实 JWT validator 和测试密钥签发的 token，明确覆盖无 token、错误 token、owner 隔离与公共 `/api/mcp` 访问链。

## 运行

```bash
./e2e/run.sh
```

统一脚本默认只运行自包含测试，不启动 Docker、MongoDB 或其他外部服务，原 Mongo 相关 CLI SKIP 用例也会实际执行。CloudPing 不再部署或依赖 coturn；普通 WebRTC 用例只允许 loopback，`pkg/hubrtc` 单独验证公网双栈 host candidate 的生成。

需要额外验证真实 Mongo Store 时，显式运行 `./e2e/run-mongodb.sh`。脚本负责下载与校验 mongod、初始化临时 replica set、执行 `pkg/taskmongo` 和同一套 CLI E2E，最后清理进程与全部临时文件。支持 macOS arm64/x86_64 与 Linux x86_64/aarch64 的固定平台包；其他平台会明确拒绝，而不是回退到外部服务。

## 已实现用例

### 生产 Agent Executor

- Hub 必须连接 MongoDB，默认装配 `agent` executor；`none` 关闭执行，`mock` 仍需显式启用。旧 `/ping` 与 `/conns` 已删除。
- `agent_executor_test.go` 使用真实 Pion WebRTC DataChannel、可编程 probe runner 和 ConnRegistry，执行生产 `agentexec`，再经 CLI/WebRTC/NDJSON 读取 Store 已提交事件。
- 覆盖 Ping 请求参数与多 cell、Traceroute 每轮独立请求和 sample_seq、重复快照增量、last-hop 提前结束、source/transport/策略/断流错误和原始错误脱敏。
- 旧 agent 没有 `agent_event_id`，测试明确保持 null，不把 Store 幂等误写成旧协议 exactly-once。

### 任务型 CLI（WebRTC 优先）

- `sources ls` 从 `/api/v1/sources` 输出稳定表格，不暴露原始 registry、endpoint 或 claims。
- Ping、Traceroute 分别强制通过 WebRTC 和 NDJSON 跑完整 HTTP＋Store 路径，检查人类可读统计和连续事件。
- WebRTC 客户端主动 offer，ICEServers 为空，不请求 client-side ICE 配置；回环 hub/client 只使用各自 loopback candidate。QUIC 是默认信令，另有真实 TLS／WSS 订阅覆盖，WSS ALPN 为 HTTP/1.1。
- `auto` 模式故意让 RTC QUIC dial 失败，随后从同一 Task 的最后连续 `stream_seq` 回退 NDJSON；事件不重复渲染，Store 中不新增第二个 Task。
- `mtr` 是 `traceroute` 的别名，复用 `kind=traceroute`，每个 `sample_seq` 是一轮路由测量；输出 hop 级 Rx/Tx/Loss 和 peer RTT，不另造 MTR 命令类型、renderer 或事件协议。CLI 的 Ping／Traceroute 统一以 `-c 0` 表示持续执行并拒绝负数，持续 Traceroute E2E 验证中断后进入 cancelled。
- `traceroute_cli_test.go` 使用可编程 Agent、生产 executor 和真实动态 IPInfo DataChannel mock，覆盖同 hop 多 IP、额外 observation、最新 timeout 指示与后续 reply 洗白，以及 Provider rDNS／ASN／位置注入后的表格输出。

### DNS Task 真实本地查询

- `dns_task_test.go` 使用真实 Pion WebRTC backhaul、生产 `agentexec` 和真实 `PingHandler`/`DNSPinger`；两个自包含 UDP resolver 均绑定 `127.0.0.1` 动态端口，不依赖公网、Docker、证书或外部秘密。
- HTTP Task API 创建两轮、双 resolver 的 A 查询，检查 `kind=dns`、resolver 展开后的 spec/plan、`CapabilityDNSProbe` 对应的 `dns` Source 能力、operation/correlation identity，以及每个结果的 rcode、answers、elapsed 和 `sample_seq`。主 resolver 返回两条 A 答案，次 resolver 返回 NXDOMAIN；两者都完成且整个 Task 为 completed。
- 同一完成日志从游标 2 经真实 WebRTC DataChannel 和有界 NDJSON replay，逐条核对事件身份；最终 Keyframe 覆盖两个 cell，并保留各自第二轮结果。
- CLI 分别以 WebRTC 执行 TXT、以 NDJSON 执行 PTR，检查实际答案、输出和持久化。另有真实 JWT validator／测试 token 保护的生产 `/api/mcp` 验收，覆盖无 token 401、DNS 工具发现、执行返回与 Store 事件一致性。
- 不应答的本地查询产生 `timeout` observation 和 `dns_reply_timeout`，但 Task 为 completed；长 Task 的显式 HTTP 取消经 backhaul 传到真实 PingHandler，最终状态为 cancelled，且未伪造查询结果。HTTP Task 不在本用例范围内。

### Hub MCP 2026-07-28 全链路验收

- `mcp_acceptance_test.go` 的 `TestMCPFullAcceptance` 使用真实 JWT validator 和测试 token、官方 Go SDK、公共 `/api/mcp`、生产 `agentexec`、动态 IPInfo Service/registry/backhaul 与可编程 Probe Agent。覆盖无 token／错误 token 401、`server/discover` 与 `resultType=complete`、工具发现、Source/Task/IPInfo 资源、Ping/Traceroute 富化与持久化、owner 隔离和运行中显式取消；DNS 的真实本地查询见上一节。
- 同一验收还经真实 `/api/v1`＋JWT 创建 513 个 probe 事件，验证 512＋剩余事件分页、resource 游标、事件身份和精确 watermark；Provider 的 RDNS 在 resolver 为空时也必须保留。
- `mcp_test.go` 继续以真实 Pion backhaul 验证生产 Agent 的 MCP Ping 路径。
- `mcp_process_acceptance_test.go` 的 `TestMCPHubProcessAcceptance` 在真实 Mongo 模式下构建并启动真实 `globalping hub` 子进程，验证公共 `/api/mcp` 的 discovery、Ping、Sources 和无／错 token 401；未设置 `CLOUDPING_TEST_MONGODB_URI` 时明确 skip，运行 `./e2e/run-mongodb.sh` 时实际执行，不启动独立 MCP 进程。

### 统一 Ping 的 TCP SYN 自动化验收

- `tcp_ping_test.go` 使用真实 Pion backhaul、生产 `agentexec` 和 HTTP Task API，验证 `kind=ping`＋`l4_packet_type=tcp`、显式端口目标、ping＋tcp capability，以及 Agent 收到的 `L4ProtoTCP`。
- 覆盖成功与 timeout、TCP reply 证据、连续 `stream_seq`/`sample_seq`、矩阵 Keyframe、CLI 的 WebRTC/NDJSON 渲染、MCP 返回与 Store 持久化，以及持续任务的显式取消和取消传播。
- root 另在隔离 Linux 容器网络中完成真实 MongoDB、Hub、带 `NET_RAW` 的 Agent 和 TCP listener 验收：直接 API、CLI 双通道、TUI、官方 MCP SDK 均通过；带域名白名单的 Agent 也实际执行了合法 TCP 目标。Chrome 验证了 ICMP/UDP/TCP 对照、TCP 矩阵/详情、刷新恢复、continuous Stop，以及显式 Source 不兼容时禁止创建、明确改选后成功。所有发布端口仅绑定回环地址。

### Store 契约（内存与真实 MongoDB 共用）

- 创建幂等：同 key/同请求返回原 Task，同 key/不同请求冲突，跨 owner 不可读。
- Task cursor 分页：同时间戳时按 task ID 确定性排序。
- 48 路并发 AppendEvent：序号从 1 开始，无重复、无已提交空洞，event ID 与序号一致。
- agent event ID 去重不推进序号；旧 agent 无 ID 时仍允许追加。
- 32 路并发 sample_seq 分配无重复；未知 plan cell 被拒绝。
- after/before 排他区间、分页、cell 过滤和全局游标语义。
- Task 状态投影与 `task.state_changed.v1` 原子提交，旧 revision 冲突不产生事件。
- change stream 只发送已提交的新事件，数据库可按同一游标 replay。
- 实际检查 writable primary、replica set 标识、必需索引及 unique 属性。

### 统一订阅器与 HTTP

- `follow=false` 精确返回 ready、指定区间事件和 end。
- watch 先于水位读取，覆盖 replay/live 交界；模拟 live seq 跳跃时从数据库补缺。
- 发送失败或订阅关闭不取消、不删除 Task，后续事件仍能提交。
- 严格 JSON、稳定 owner、Idempotency-Key、跨 owner 404、未来 cursor 冲突。
- NDJSON 与 Keyframe 读取同一份已提交事件；历史 Keyframe 不受水位后事件影响。

### Pion mock UA

- 完整 offer/answer、loopback ICE/DTLS、ordered reliable DataChannel、ready/replay/live。
- `pkg/hubrtc` 使用真实 Pion answer 验证公网 IPv4/IPv6 host candidate、固定 UDPMux 端口和 Hub `setup:passive`；不把该生成测试描述为公网连通性验收。
- client 不请求或加载 ICE server 配置；本目录的 UA 与 hub 仅使用 loopback host candidate。
- `stream.ack.v1`、`stream.ping.v1`/`stream.pong.v1`。
- 第一个 UA 收到并 ack seq 2 后关闭；无订阅期间 mock executor 继续提交 seq 3/4。
- 新 UA 以 after=2 重连，只收到 seq 3/4，不重复创建 Task，不依赖旧 PeerConnection。
- DELETE rtc-session 只释放订阅，Task 保持 active。
- 超过 highest-sent 的 ack 返回 `invalid_ack` 和恢复游标，优雅关闭只影响订阅。
- 同一 Task 可通过 NDJSON 有界回退和历史 Keyframe 恢复，游标语义不变。

## 本地 CLI 演示

先构建二进制并启动 MongoDB，然后在一个终端显式启动 mock 开发 hub（替换本地测试 secret，不要使用生产凭据）。这个最小演示显式关闭 QUIC listener，只验证当前 NDJSON 通道；完整 QUIC／WSS＋WebRTC 验证使用上述 E2E：

```bash
go build -o bin/globalping ./cmd/globalping
./e2e/start-mongodb.sh
export CLOUDPING_MONGODB_URI='mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true'
export JWT_SECRET='replace-with-a-local-test-secret'
./bin/globalping hub \
  --public-http-listen-address=127.0.0.1:8082 \
  --jwt-quic-listen-address= \
  --jwt-auth-secret-from-env=JWT_SECRET \
  --allow-anonymous=false \
  --task-executor=mock \
  --mock-task-source=mock-source
```

在另一个终端使用同一**本地测试** secret 生成短期 token，然后运行：

```bash
export JWT_SECRET='replace-with-a-local-test-secret'
export CLOUDPING_JWT_TOKEN="$(./bin/globalping jwt sign --subject=local-cli --jwt-valid-ttl=15m)"
export CLOUDPING_HUB_URL='http://127.0.0.1:8082/api'
./bin/globalping cli sources ls
./bin/globalping cli ping --source=mock-source --transport=ndjson -c 4 192.0.2.1
./bin/globalping cli traceroute --source=mock-source --transport=ndjson --max-hops=5 192.0.2.1
./bin/globalping cli mtr --source=mock-source --transport=ndjson -c 3 --interval=100ms 192.0.2.1
# 显式验证同一 API 的兼容通道
./bin/globalping cli ping --source=mock-source --transport=ndjson -c 2 192.0.2.1
```

`--task-executor=mock` 必须显式配置，日志会警告结果不是实际测量。生产真实 agent executor、lease/failover 和取消仍未由该演示覆盖。

## 明确未覆盖

- 真实公网 NAT、双栈 UDPMux hostPort、raw socket 权限和新版 WebRTC backhaul 部署验收；当前协议测试使用真实 Pion DataChannel＋可编程 runner。`pkg/cli` 另有动态 agent 闭环，验证无 `--source` 注册、owner 隔离、Task 持久化和退出注销。完整 controller lease/failover、desired-state 与 tombstone API 仍未实现。
- 真实浏览器交互、公网 NAT、ICE-TCP、多 hub change-stream resume token 恢复不由本目录覆盖。Hub 嵌入静态资源和公共 `/api` 的进程级 smoke test 另见 `scripts/integration/run_web_integration_test.sh`；Web 的 Ping/Traceroute Source、主线程 RTC、Dedicated Worker WT/WS 信令、游标恢复和取消不以本目录的 mock UA 用例代替 Chrome 验收。
- 生产级背压暂停/恢复、多订阅压力、hub 重启与 MongoDB 故障注入。
- exactly-once：协议明确是 at-least-once delivery + 客户端按 event_id/stream_seq 幂等。
