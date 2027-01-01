# Backhaul WebRTC 数据面与动态 Agent 设计

> 状态：已实现并通过单元、race、MongoDB E2E 与本地真实 QUIC 进程验收；公网部署改为双栈 UDPMux host candidate，具体验收以最新工作笔记为准
> 日期：2026-12-15
> 复核：2026-12-31；旧 `/ping`、`/conns` 及 hub-agent HTTP/NDJSON 兼容路径均已删除，当前唯一探测数据面是 `cloudping.backhaul.v1` DataChannel
> 适用范围：hub ↔ agent backhaul、常驻 agent、任务型 CLI 动态 agent

## 1. 目标与边界

本次把 backhaul 明确拆成两个平面：

- **控制面**：hub 暴露公共 WSS 或 QUIC 端点，agent 主动出站连接；承载注册、能力、心跳和 WebRTC SDP 信令。
- **数据面**：agent 创建 WebRTC offer 和 ordered reliable DataChannel，hub answer；探测请求、探测事件、结束与取消都走 DataChannel。

agent／CLI 位于 NAT 后是默认场景。任何实现都不得要求 agent 暴露公共 HTTP／HTTPS 探测端点，也不得在控制面 QUIC 连接上反向启动 HTTP 服务。WebRTC 的候选收集与连通性检查由 ICE 完成；Hub 通过固定公网 UDPMux host candidate 接收检查并学习客户端 prflx 地址，客户端不需要 STUN／TURN 配置。

本次不要求 hub 与 agent 向后兼容，二者必须成对升级。CLI 的 Task 事件订阅是另一条通道：默认经 JWT-over-QUIC，显式选择时经公共 WSS `/api/ws` 协商 SDP 与 Trickle ICE candidate，再由 `cloudping.task-events.v1` DataChannel 承载业务事件，不与 backhaul 共用 DataChannel label、消息或生命周期。Web 当前同样使用该 DataChannel：主线程持有 RTC，Dedicated Worker 优先 WebTransport、失败回退 WebSocket 信令，浏览器不使用 NDJSON 作为事件数据面。

首版保留现有 `pinger.PingEvent` 作为探测业务 payload，但改为“一条 DataChannel message 携带一个完整 JSON value”。NDJSON 换行分帧不再是 hub-agent 数据面协议。当前 `/api/v1` Task 的 HTTP NDJSON 只用于客户端事件订阅；旧公网 `/ping` 已删除，hub 内部只能通过新 backhaul 获取 Agent 结果。

## 2. 模块职责

| 模块 | 职责 | 明确不负责 |
|---|---|---|
| `pkg/backhaul` | SDP offer/answer、DataChannel 校验、版本化消息、请求多路复用、取消、hub 侧 `Pinger` 适配 | agent 注册、JWT、Task/MongoDB、HTTP |
| `pkg/agent` | 常驻／临时 agent 的统一 `New` 构造入口、默认能力和统一本地 probe runner 构造 | CLI 渲染、Task 订阅、另一种旁路实现 |
| `pkg/nodereg` | agent 主动 WSS/QUIC 控制连接、注册/能力/心跳、SDP 信令转发、连接注册表 | 反向 HTTP 服务、探测实现 |
| `pkg/handler` | hub 的 WSS/QUIC 控制入口和共享目标策略；本地 `PingHandler` 只执行探测 | 旧 `/ping` 适配、hub-agent NDJSON client/server |
| `pkg/agentexec` | Task plan → backhaul request → 持久化 TaskEvent | 选择 HTTP/QUIC/NDJSON transport |
| `pkg/cli` | 常驻 agent 与 CLI 动态 agent 的组合装配、参数和生命周期 | 另写一套信令或数据协议 |

`ConnRegistryData` 只保存控制面元数据、所有权和当前 `backhaul.Peer` 引用。WebRTC/DTLS/SCTP 对象属于进程局部状态，不进入公共 DTO 或持久化文档。

## 3. 控制面拓扑与鉴权

```text
常驻 agent ─┐
            ├─ 主动 WSS / QUIC → hub 公共控制端点
CLI 临时 agent ┘              │
                              ├─ register / attributes / echo
                              └─ backhaul offer / answer

agent PeerConnection ⇄ ICE/DTLS/SCTP ⇄ hub PeerConnection
agent DataChannel  ⇄ probe messages  ⇄ hub DataChannel
```

- QUIC 继续区分 JWT-over-QUIC 与 mTLS-over-QUIC；端口均为部署配置。
- WSS 可位于 hub 直连 HTTP 服务或反向代理的 WebSocket path。mTLS WSS 与公共 JWT WSS 使用同一消息处理器。
- 公共 JWT WSS 在 upgrade 和 register 时都要求有效身份；agent 不在 URL query 中携带 token。
- agent 使用同一个已验证控制连接发送 offer。offer 未注册、版本不符或 DataChannel 参数不符时拒绝并清理 PeerConnection。
- SDP、ICE ufrag/pwd 和 JWT 不进入业务日志、TaskEvent 或 source DTO。

## 4. SDP 与 DataChannel 建立

1. agent 建立 WSS/QUIC 控制连接，发送 register 与 attributes。
2. agent 创建 PeerConnection 和 DataChannel，设置本端 offer 后立即生成初始 SDP，不等待 ICE gathering 完成。
3. agent 在控制面发送 `backhaul_offer`，随后通过 `backhaul_candidate` 增量发送 candidate 和 end-of-candidates。
4. hub 校验注册状态与协议版本，设置 remote offer，创建并设置 answer 后立即返回初始 SDP。
5. hub 在同一控制连接返回 `backhaul_answer`，随后通过 `backhaul_candidate` 增量发送 candidate 和 end-of-candidates；早到 candidate 在远端 SDP 设置前有序缓存。
6. agent 设置 remote answer；双方在 candidate 到达时立即执行 ICE 检查，不等待完整 gathering，随后等待 DataChannel `OnOpen`。
7. 只有 DataChannel 已打开的 source 才是可调度 source。控制面心跳本身不代表数据面可用。

当前只使用 Trickle ICE，一个控制连接最多一个活跃 backhaul session。新 offer 替代旧 session 时先关闭旧 PeerConnection。不做 ICE restart；失败后由 agent 重建控制会话和 PeerConnection。控制面 TLS 只使用系统 CA store；本地自签名测试必须显式使用 `--insecure`，不加载私有 CA。

固定参数：

```text
DataChannel label = cloudping.backhaul.v1
ordered = true
maxRetransmits = unset
maxPacketLifeTime = unset
negotiated = false
```

agent 是唯一初始 offerer，因此没有双 offerer glare，也不需要 Perfect Negotiation。DTLS 角色固定为 client/agent offer 携带 `a=setup:actpass`，hub answerer 通过 Pion `SetAnsweringDTLSRole(DTLSRoleServer)` 回复 `a=setup:passive`；测试直接检查 SDP，而不只检查连接状态。

client/agent 使用空 ICE 配置。Hub 在固定 UDP 端口运行 Universal UDPMux，通过同端口 hostPort 和公网地址重写发布双栈 host candidate；Pod 保持普通网络，不使用 hostNetwork。Task、backhaul 与 Provider 共用 Hub 侧 UDPMux。旧 `/v1/rtc/ice-servers`、Mongo ICE 配置和 CloudPing coturn 已移除。

## 5. 控制面信令

现有控制消息增加三个可选字段：

```json
{
  "backhaul_offer": {
    "protocol_version": "1.0",
    "session_id": "uuid",
    "description": {"type": "offer", "sdp": "..."}
  }
}
```

```json
{
  "backhaul_answer": {
    "protocol_version": "1.0",
    "session_id": "uuid",
    "description": {"type": "answer", "sdp": "..."}
  }
}
```

初始 SDP 之后，双向使用 `backhaul_candidate`：`protocol_version`、`session_id`、`candidate`（Pion `ICECandidateInit`）以及可选 `end_of_candidates`。candidate 逐条有序发送，gathering 完成也显式通知；不以候选地址、SDP 或 ICE 临时凭据写日志。

信令错误使用 `backhaul_error`，包含 `protocol_version`、`session_id` 和脱敏的 `code/message`。answer 的 session ID 必须匹配当前 offer；迟到或不匹配的 answer/candidate 不得作用于新 session。

注册能力新增 `BackhaulProtocol=1.0`。原 `SupportQUICTunnel` 和 `HttpEndpoint` 不再具有数据面含义并删除。

## 6. DataChannel 消息协议

所有消息均为 UTF-8 JSON text message，不使用换行分帧，不允许应用层碎片重组。公共信封：

| 字段 | 说明 |
|---|---|
| `protocol_version` | 当前为 `1.0` |
| `message_type` | 下表所列类型之一 |
| `request_id` | 一次逻辑远程调用的 UUID；同连接内不可复用 |
| `request` | 仅 `probe.request.v1` 携带 |
| `event` | 仅 `probe.event.v1` 携带 |
| `error` | 可选结构化、脱敏错误 |

| message_type | 方向 | 含义 |
|---|---|---|
| `probe.request.v1` | hub → agent | 开始一个探测调用 |
| `probe.cancel.v1` | hub → agent | 取消指定调用 |
| `probe.event.v1` | agent → hub | 一个 `pinger.PingEvent` |
| `probe.end.v1` | agent → hub | 调用正常结束或因协议/执行错误结束 |

### 6.1 请求

`probe.request.v1` 使用显式 snake_case DTO，不序列化 Go interface 或 HTTP URL query。字段覆盖现有 `SimplePingRequest`：from、targets、count、interval、timeout、TTL 表达式、地址族、resolver、L4/L7、DNS/HTTP target 和 payload 等。

TTL 在线上是字符串，例如 `64`、`1,2,3` 或 `auto(1)`；agent 使用与旧请求解析相同的 TTL parser 恢复具体 generator。HTTP target 中敏感 header 的保护规则不因更换传输而放松。请求不再携带 IPInfo Provider；rDNS／IPInfo 由 hub 在事件回流后通过独立动态 Provider 尽力补充，详见 `Hub-IPInfo注入与动态Provider设计.md`。

agent 校验 request 的 `from` 与当前注册 node name 一致，防止错误路由或一个软件实体冒充另一 source。并发 request 通过 `request_id` 隔离，结束消息只结束对应调用。

### 6.2 事件与结束

```json
{
  "protocol_version": "1.0",
  "message_type": "probe.event.v1",
  "request_id": "019b...",
  "event": {
    "data": {"Seq": 1, "TTL": 64},
    "metadata": {"from": "agent-a", "target": "192.0.2.1"}
  }
}
```

`probe.end.v1` 必须发送，即使没有任何探测事件。hub 在收到 end 后关闭该调用的本地事件流；end 的 error 映射为传输/协议失败，不伪装成网络 timeout。迟到的重复 event/end 按 request ID 生命周期忽略，不重新打开已结束调用。

### 6.3 取消与背压

hub context 取消时发送 `probe.cancel.v1` 并停止向调用方交付事件。agent 取消对应本地 pinger，清理 request 状态并发送 end。DataChannel 关闭会使全部未完成调用以 `backhaul_closed` 结束。

发送使用互斥保护和 bufferedAmount 高水位；溢出对应调用以 `backpressure_exceeded` 结束，不能无限排队。消息大小设硬上限，非法 JSON、未知版本、未知类型或过大消息使 session 失败，而不是尝试猜测修复。

## 7. 常驻 agent 的变化

常驻 agent 仍负责真实 L3—L7 探测、目标范围、速率限制和可选 Prometheus 指标，但不再启动 `/simpleping` HTTP 服务，也不再查询或注入 rDNS／IPInfo。Hub 在事件回流后通过独立动态 Provider 尽力 enrichment，详见 `Hub-IPInfo注入与动态Provider设计.md`。以下启动方式与代码路径删除：

- `--http-endpoint`、`--http-listen-address`、`--tls-listen-address`；
- agent 的 HTTP server certificate/listener 装配；
- QUIC 连接上的 `http3.Server` 与 hub 的 `http3.Transport.NewRawClientConn`；
- `SimpleRemotePinger` 的 HTTP/NDJSON 实现。

控制连接断开后，agent 关闭当前 PeerConnection 和所有本地探测调用，再按既有策略重连。注册表删除连接时也关闭对应 backhaul Peer，避免遗留后台探测。

## 8. CLI 动态 agent

### 8.1 默认行为

三个测量命令具有不同语义：

```text
globalping cli ping --source=agent-a 192.0.2.1
  → 使用既有 source，不创建本地 agent

globalping cli ping 192.0.2.1
  → 创建 cli-<uuid> 临时 agent
  → 默认从 Hub 主机名派生 QUIC :18448，或显式配置 WSS
  → 完成 register + SDP + DataChannel OnOpen
  → 以该临时 source 创建 Task
  → 本地执行探测，hub 持久化事件
  → CLI 继续通过 Task API 的 WebRTC/NDJSON 订阅渲染同一事件日志
```

CLI 不在缺省 source 时自动选择“唯一现有 agent”，也不在本地绕过 hub 直接渲染结果。默认动态 agent 使用与常驻 agent 相同的本地探测执行器，不使用 taskmock；没有 raw socket 权限时产生真实错误事件，不伪造成功测量。

### 8.2 配置与生命周期

默认从 `--hub-url` 的主机名派生 QUIC `18448`，减少控制握手 RTT；可用 `--backhaul-quic-address` 覆盖。使用 `--signaling-transport=wss` 显式选择 WSS。非空 `--backhaul-url` 必须已是绝对 `ws://` 或 `wss://` URL 并原样使用；未覆盖时才从 `--hub-url` 按 `http→ws`、`https→wss` 转换并追加实际公共 `/api/ws`。TLS 统一使用系统 CA store，`--insecure` 仅用于本地测试。JWT 默认复用 `--token-from-env`，不打印或写入 Task。

临时 agent 的生命周期覆盖 Task 创建和订阅观看。CLI 正常完成或收到信号后关闭控制连接和 PeerConnection，hub 随即注销 source。它是有意短生命的 vantage point，不承诺 CLI 退出后仍继续执行。

### 8.3 所有权隔离

动态注册带 `ephemeral=true`。hub 仅允许具有稳定 subject 的 JWT 创建这种注册，并保存 `(owner_subject, connection)`：

- `/api/v1/sources` 只向同一 subject 显示该临时 source；旧 `/conns` 已删除；
- Task executor 只能把相同 owner 的 Task 调度到它；
- 控制连接关闭即删除注册，不保留可枚举档案。

常驻 agent 没有这一限制。随机 source name 只是标识符，不替代授权。

## 9. 现行兼容与删除范围

hub/agent 成对升级，因此不保留旧 `/simpleping`、HTTP endpoint fallback、QUIC reverse HTTP 或“WebRTC 失败后退回 hub-agent NDJSON”。ICE/DTLS 失败是 source 不可用，不是静默换协议的理由。

当前保留的外部行为：

- CLI 的 TaskEvent 仍可从 MongoDB replay，并通过 Task NDJSON 或 Task WebRTC 订阅；Web 的 Source、Ping/Traceroute/DNS 已接入同一 Task 模型，当前使用 `cloudping.task-events.v1` DataChannel 重放与连续游标恢复，浏览器不使用 NDJSON 作为事件数据面；
- 控制面注册、能力和 echo 的基本语义；
- QUIC JWT 与 mTLS 两种认证边界。

旧公网 `/ping`、公共 `/api/ping` 和 `/conns` 已删除，不再保持其请求参数、NDJSON 响应或注册表 DTO 兼容。TUI/Email、Bot 与 Web Ping/Traceroute/DNS 已迁移到 `/api/v1` Task 路径，统一 Ping 支持 ICMP、UDP 和 TCP SYN，DNS 使用独立 spec 和 `probe.dns.result.v1`，Hub 内 MCP 也复用同一 Task service；不得以恢复旧路由作为 HTTP 的过渡。

这次不实现 Task lease/failover、跨 hub backhaul 迁移、DataChannel exactly-once 或 ICE restart。Trickle ICE 是唯一协商方式，不保留 non-trickle 分支。request ID 只关联一次调用，不被冒充为持久化 `agent_event_id`。

## 10. 验证矩阵

1. **协议单元测试**：请求 DTO/TTL 往返、版本和 label 校验、并发 request ID、event/end、取消、断链与未知迟到消息。
2. **真实 Pion 测试**：agent offer → hub answer → DataChannel open；探测事件经 DataChannel 到达 hub；控制连接关闭清理 session。
3. **executor 测试**：以真实 backhaul mock runner 替代 HTTP mock agent，覆盖 Ping、重复快照、Traceroute、多 source、错误脱敏、提前 end、seq 缺口和 respond-range。
4. **CLI 闭环测试**：无 `--source` 启动临时 agent，经公共 WSS 注册和真实 DataChannel 执行；Task API 订阅返回结果；同 owner 可见、异 owner 不可见/不可调度；关闭后 source 消失。
5. **控制面测试**：WSS 与 QUIC 共用信令处理器；JWT 必填；offer answer session 匹配；agent 没有任何公共探测 HTTP listener。
6. **回归**：Task WebRTC/NDJSON 订阅、MongoDB E2E、UDPMux 双栈 candidate 与 DTLS 角色、race、全仓测试和二进制构建。

公网 NAT、双栈 hostPort 源地址保持、真实 raw socket 权限和多操作系统部署仍需单独实测，不能仅由 loopback Pion 测试推断通过。
