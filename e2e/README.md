# Hub + mock WebRTC UA 端到端测试

真实 Linux NET_RAW agent＋JWT-over-QUIC 的独立部署验收（含环境、启动命令、地址类型、完整 CLI 输出和 Mongo 结果）见 `../docs/真实QUIC-Agent验收记录.md`；本文件以下主要描述可重复的自动化 E2E。

本目录验证持久化 Task 的最小垂直切片，不启动 Web，不运行真实 probe agent，也不依赖公网 STUN/TURN。被测服务端是 `taskapi.Hub` 的真实 HTTP 与 Pion WebRTC 路由；同一 handler 可由 `globalping hub` 在配置 `CLOUDPING_MONGODB_URI` 后挂载。mock executor 直接调用与生产 hub 相同的 Store 接口，因此测试重点是持久化事件、订阅协议、CLI 和恢复语义，而不是 agent 探测本身。

除 Pion mock UA 外，`task_cli_test.go` 还运行真实 `globalping cli` 命令实现：默认/强制 WebRTC DataChannel 优先，NDJSON 使用同一 Task 和游标回退。CLI 作为主动 offerer，client-side ICE servers 为空；hub answer 使用自身 server-side ICE 配置。测试不会把文档地址上的 mock 结果描述为真实网络测量。

## 拓扑

```text
Pion mock UA ── HTTP offer/answer ──> taskapi.Hub ── MongoDB 事务/索引
     │  loopback ICE/DTLS/SCTP             │             │
     └──── ordered reliable DataChannel ───┘             │
                                                         └── single-node replica set
                                                             change streams + replay
```

- 两端显式启用 loopback candidate，并过滤掉所有非 loopback IP；mDNS 被禁用。
- Pion 自动使用临时 DTLS 证书，不需要仓库内保存证书或私钥。
- MongoDB 使用单节点 replica set，而不是 standalone；`start-mongodb.sh` 会显式初始化并等待 writable primary。
- 容器只暴露 `127.0.0.1:27018`，可用 `MONGODB_PORT` 修改。
- 测试不读取或写入生产数据库，每个用例使用独立随机数据库并在结束时删除。
- E2E 以测试 subject 中间件提供稳定 owner；真实 `globalping hub` 部署仍复用现有 JWT 中间件，本目录不额外伪装生产认证验收。

## 运行

```bash
./e2e/run.sh
```

统一脚本会启动 MongoDB 与本地 coturn，设置一次性测试 TURN 配置，并运行核心实体、配置仓库、hub API、配置命令和全部 E2E。coturn 使用局域网 external/internal 地址映射；可用 `TURN_EXTERNAL_IP` 指定本机测试地址。普通用例仍只允许 loopback，TURN 用例只允许 loopback 加该测试地址。

也可以分步执行：

```bash
./e2e/start-mongodb.sh
export CLOUDPING_TEST_MONGODB_URI='mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true'
go test -v ./pkg/taskmongo
go test -v ./e2e
```

停止容器（默认保留数据卷以便快速重跑）：

```bash
./e2e/start-mongodb.sh --stop
./e2e/start-turn.sh --stop
```

如需完全清理测试数据卷，可在本目录对应 Compose 配置上执行 `docker compose -p cloudping-e2e-mongodb -f e2e/mongodb.compose.yaml down -v`。

## 已实现用例

### 生产 Agent Executor

- 普通 Mongo hub 默认装配 `agent` executor；`none` 关闭执行，`mock` 仍需显式启用。旧 `/ping` 行为不变。
- `agent_executor_test.go` 使用真实 Pion WebRTC DataChannel、可编程 probe runner 和 ConnRegistry，执行生产 `agentexec`，再经 CLI/WebRTC/NDJSON 读取 MongoDB 已提交事件。
- 覆盖 Ping 请求参数与多 cell、Traceroute 每轮独立请求和 sample_seq、重复快照增量、last-hop 提前结束、source/transport/策略/断流错误和原始错误脱敏。
- 旧 agent 没有 `agent_event_id`，测试明确保持 null，不把 Store 幂等误写成旧协议 exactly-once。

### 任务型 CLI（WebRTC 优先）

- `sources ls` 从 `/v1/sources` 输出稳定表格，不暴露原始 registry、endpoint 或 claims。
- Ping、Traceroute、MTR 分别强制通过 WebRTC 和 NDJSON 跑完整 HTTP＋MongoDB 路径，检查人类可读统计和数据库连续事件。
- WebRTC 客户端主动 offer，ICEServers 为空，不请求 client-side ICE 配置；回环 hub/client 只使用各自 loopback candidate。
- `auto` 模式故意让 RTC 信令返回 503，随后从同一 Task 的最后连续 `stream_seq` 回退 NDJSON；事件不重复渲染，MongoDB 中不新增第二个 Task。
- MTR 复用 `kind=traceroute`，每个 `sample_seq` 是一轮路由测量；输出 hop 级 Loss/Snt/RTT，不另造 MTR 事件协议。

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
- MongoDB server/client ICE 配置分别用于 hub 和 UA；本地 coturn 下双方 relay-only 建连，并检查 selected candidate pair 为 relay-to-relay。
- client ICE 按 Origin 的 scheme/host/port 过滤，全局项、默认端口、null/missing Origin、server-side 防泄漏和缓存头均有测试。
- `stream.ack.v1`、`stream.ping.v1`/`stream.pong.v1`。
- 第一个 UA 收到并 ack seq 2 后关闭；无订阅期间 mock executor 继续提交 seq 3/4。
- 新 UA 以 after=2 重连，只收到 seq 3/4，不重复创建 Task，不依赖旧 PeerConnection。
- DELETE rtc-session 只释放订阅，Task 保持 active。
- 超过 highest-sent 的 ack 返回 `invalid_ack` 和恢复游标，优雅关闭只影响订阅。
- 非 SDP offer 返回 422，不改变 Task。
- 同一 Task 可通过 NDJSON 有界回退和历史 Keyframe 恢复，游标语义不变。

## 本地 CLI 演示

先构建二进制并启动 MongoDB，然后在一个终端显式启动 mock 开发 hub（替换本地测试 secret，不要使用生产凭据）：

```bash
go build -o bin/globalping ./cmd/globalping
./e2e/start-mongodb.sh
export CLOUDPING_MONGODB_URI='mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true'
export JWT_SECRET='replace-with-a-local-test-secret'
./bin/globalping hub \
  --public-http-listen-address=127.0.0.1:8082 \
  --jwt-auth-secret-from-env=JWT_SECRET \
  --allow-anonymous=false \
  --task-executor=mock \
  --mock-task-source=mock-source
```

在另一个终端使用同一**本地测试** secret 生成短期 token，然后运行：

```bash
export JWT_SECRET='replace-with-a-local-test-secret'
export CLOUDPING_JWT_TOKEN="$(./bin/globalping jwt sign --subject=local-cli --jwt-valid-ttl=15m)"
export CLOUDPING_HUB_URL='http://127.0.0.1:8082'
./bin/globalping cli sources ls
./bin/globalping cli ping --source=mock-source --transport=webrtc -c 4 192.0.2.1
./bin/globalping cli traceroute --source=mock-source --max-hops=5 192.0.2.1
./bin/globalping cli mtr --source=mock-source -c 3 --interval=100ms 192.0.2.1
# 显式验证同一 API 的兼容通道
./bin/globalping cli ping --source=mock-source --transport=ndjson -c 2 192.0.2.1
```

`--task-executor=mock` 必须显式配置，日志会警告结果不是实际测量。生产真实 agent executor、lease/failover 和取消仍未由该演示覆盖。

## 明确未覆盖

- 真实公网 NAT/TURN、raw socket 权限和新版 WebRTC backhaul 部署验收；当前协议测试使用真实 Pion DataChannel＋可编程 runner。`pkg/cli` 另有动态 agent 闭环，验证无 `--source` 注册、owner 隔离、Task 持久化和退出注销。完整 controller lease/failover、desired-state 与 tombstone API 仍未实现。
- 浏览器、公网 NAT、TURN UDP/TCP/TLS、Trickle ICE、多 hub change-stream resume token 恢复。
- 前端 snapshot/live 双 map；其比较函数已有 Go 单元测试，但尚未接入 Web。
- 生产级背压暂停/恢复、多订阅压力、hub 重启与 MongoDB 故障注入。
- exactly-once：协议明确是 at-least-once delivery + 客户端按 event_id/stream_seq 幂等。
