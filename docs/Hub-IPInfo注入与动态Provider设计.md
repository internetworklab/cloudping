# Hub IPInfo 注入与软件化动态 Provider 设计

> 状态：已实现并通过单元、race、MongoDB E2E 与独立 WSS／QUIC 进程验收；公网数据面改用 Hub 双栈 UDPMux，未覆盖边界见第 13 节
> 日期：2026-12-16
> 适用范围：hub ↔ agent 探测事件 enrichment、hub ↔ IPInfo Provider 控制面与 WebRTC 数据面、`globalping ipinfo register/query`
> 前置文档：`Backhaul-WebRTC数据面与动态Agent设计.md`、`核心模块无状态化和热重载支持.md`

## 1. 背景与目标

Agent 是网络观测执行器，不应同时承担 GeoIP、IPInfo 或 rDNS 数据服务。旧实现把 adapter registry、外部 API 凭据、缓存和 rDNS 查询装进每个 Agent，并让 `ipInfoProviderName` 穿过 hub-agent 请求，导致部署职责、故障域和扩容方式都被错误绑定。

本次确立两个独立目标：

1. **Hub 唯一负责 enrichment。** Agent 只产生原始探测事件；Hub 收到事件后，尽力向其中补充 rDNS、ASN／ISP、地理位置与经纬度，再写入持久化 Task 事件，供 CLI、TUI、Bot 和 Hub 内置 MCP 等访问适配器使用。
2. **Provider 是软件化动态组件。** 任何实现既定信令与数据协议的程序或程序片段都能成为 Provider，不要求它是常驻“真实服务”。Provider 主动连接 Hub，通过 WebRTC DataChannel 接收独立查询。

同时提供：

- `globalping ipinfo register`：可独立运行和水平扩展的 Provider 进程；
- `globalping ipinfo query`：通过 Hub 手动查询和调试同一动态 Provider 路径；
- 同一逻辑 Provider 名称下多个实例的近似均匀、稳定分流。

本次不追求旧 Agent IPInfo 配置或 backhaul 请求字段兼容。Agent 与 Provider 应成对升级，旧 Agent 侧查询能力直接删除。

## 2. 不变量与职责边界

| 组件 | 负责 | 明确不负责 |
|---|---|---|
| Agent／动态 Agent | L3—L7 探测、目标策略、原始 reply／tracker 事件 | IPInfo、GeoIP、rDNS、Provider 选择、Provider 凭据 |
| Hub | Agent 事件 enrichment、单次 deadline、Provider 注册与分流、查询 API、Task 持久化 | 把 enrichment 失败升级为探测失败 |
| IPInfo Provider | 本地／上游 adapter、auto 路由、缓存、可选 rDNS、执行单次查询 | Agent 注册、探测调度、Task／MongoDB |
| `ipinfo query` | 用户手动调用 Hub 查询接口并显示结果 | 绕过 Hub 直连某个实例或参与生产分流 |

必须保持：

- enrichment 不改变原始网络观测、RTT、ICMP 结果、timeout 或 Task 主 outcome；
- 每个事件都有独立且有界的 enrichment 预算，默认 `1s`，由 Hub 配置；
- 单次查询不重试，不因未命中、超时、未注册、ICE／DTLS／DataChannel 状态异常而注销 Provider；
- Agent 请求不再携带 `IPInfoProviderName`，Agent 构造也不再接收 IPInfo registry；
- Provider 使用空 ICE，Hub answerer 复用公网双栈 UDPMux host candidate；
- 不在事件、笔记或普通日志中写入 JWT、上游 API key 或 SDP／ICE 临时凭据。

## 3. 总体拓扑

```text
resident agent ─┐
                ├─ WSS / QUIC control ─→ Hub
software agent ─┘         │              │
                          │              ├─ probe backhaul answer
                          │              └─ IPInfo backhaul answer
                          ▼
              agent offer / hub answer
              cloudping.backhaul.v1
                          │
                          ▼
                  raw probe events
                          │
                          ▼
                Hub best-effort enricher
                          │ ipinfo.query.v1
                          ▼
              cloudping.ipinfo.v1 DataChannel
                          ▲
IPInfo Provider instances ┘
  register ─→ WSS / QUIC ─→ SDP offer ─→ DataChannel OnOpen
```

Probe backhaul 与 IPInfo backhaul 是两条不同的 DataChannel，使用不同 label 和消息协议。二者只共享通用 WebRTC 传输与 Hub 的公开控制入口，不能混用 request ID、registry 或业务 handler。

## 4. 共享 WebRTC 数据通道基础

将现有 backhaul 中与业务无关的部分提取到 `pkg/datachannel`：

- Trickle ICE：初始 SDP offer／answer 立即交换，candidate 与 end-of-candidates 通过已认证控制连接增量发送；
- ordered、reliable、non-negotiated DataChannel；
- offerer 携带 `a=setup:actpass`，Hub answerer 通过 Pion `SetAnsweringDTLSRole(DTLSRoleServer)` 回复 `a=setup:passive`；
- session ID 校验、DataChannel ready／done、连接状态、显式 Close；
- text frame 发送互斥、消息大小上限与 bufferedAmount 高水位；
- 新 offer 可替换同一控制连接上的旧数据面，旧调用按通道关闭结束。

`pkg/backhaul` 继续拥有探测 request／event／cancel／end 语义；IPInfo 包拥有查询 RPC 语义。共享层不得 import `pinger`、`ipinfo`、`nodereg` 或 HTTP。

当前只使用 Trickle ICE，不引入双 offerer glare 或 Perfect Negotiation。若实现 ICE restart，也必须通过同一已认证控制连接上的新 offer 完成；查询本身不等待 restart 成功。控制面 TLS 统一使用系统 CA store，不提供私有 CA 配置入口。

## 5. Provider 控制面

### 5.1 注册身份

复用现有 `MessagePayload`，增加角色与独立的 IPInfo SDP 字段：

```json
{
  "register": {
    "node_name": "ipinfo-7f3c...",
    "role": "ipinfo_provider",
    "provider_name": "auto",
    "token": "..."
  }
}
```

- 缺省 `role` 仍是 `agent`，现有 Agent 路径不改变；
- `node_name` 是实例标识，`provider_name` 是逻辑分组，缺省为 `auto`；
- 同一 `provider_name` 可对应多个并发控制连接和实例；
- JWT 与 mTLS 入口继续沿用各自认证边界；公共 WSS／JWT QUIC 不在 URL query 中传 token；
- Provider 与 Agent 使用不同 registry。Provider 不出现在 sources、probe capability 或 Agent owner 调度视图中。

控制消息增加：

```text
ipinfo_offer       provider → hub
ipinfo_answer      hub → provider
ipinfo_error       hub → provider
```

它们与 `backhaul_offer/answer/error` 使用相同的通用 Signal 结构，但 `protocol_version` 属于各自协议。只有已完成 Provider 注册的控制连接可以提交 IPInfo offer。SDP answer 的 session ID 必须匹配，迟到 answer 不得作用于新 session。

### 5.2 生命周期

- 控制连接建立时只创建空连接记录，不代表 Provider 可查询；
- register 后进入逻辑 registry，但 DataChannel 未 OnOpen 时查询按 unavailable 降级；
- 新 offer 替换旧 Peer，不删除逻辑注册；
- 单次 RPC 失败、超时、背压、ICE restart、DTLS 丢包或 DataChannel 关闭均不触发注销；
- 真实控制连接关闭才删除该连接对应的 Provider 实例，并关闭其 Peer；
- Provider 进程断线重连沿用现有控制客户端模式，每次重连重新注册、交换 SDP 并等待 OnOpen。

## 6. IPInfo DataChannel 协议

固定参数：

```text
protocol_version = 1.0
DataChannel label = cloudping.ipinfo.v1
ordered = true
maxRetransmits = unset
maxPacketLifeTime = unset
negotiated = false
```

一条 text message 携带一个完整 JSON value，不使用 NDJSON 分帧。信封包含 `protocol_version`、`message_type`、`request_id`，以及按需出现的 `query`、`result` 或 `error`。

### 6.1 查询

```json
{
  "protocol_version": "1.0",
  "message_type": "ipinfo.query.v1",
  "request_id": "019b...",
  "query": {"ip": "192.0.2.1"}
}
```

`request_id` 关联一次独立 RPC。同一 Peer 可并发处理多个查询；重复 request ID、非法 IP、非法 JSON、未知版本或未知类型必须被明确拒绝，不猜测修复。

### 6.2 结果与未命中

```json
{
  "protocol_version": "1.0",
  "message_type": "ipinfo.result.v1",
  "request_id": "019b...",
  "result": {
    "ASN": "AS64500",
    "ISP": "Example Net",
    "Location": "Vienna, Austria",
    "City": "Vienna",
    "Country": "Austria",
    "ISO3166Alpha2": "AT",
    "Exact": {"Latitude": 48.2082, "Longitude": 16.3738},
    "RDNS": ["192-0-2-1.example.net"]
  }
}
```

字段沿用 `BasicIPInfo` 的现有 Go JSON 外观，并增加可选 `RDNS`。所有业务字段均可缺失；缺失不代表错误。`result` 为 null 表示明确未命中，也属于正常结果。

Provider 的本地查询服务在单次调用上下文中执行 adapter 查询，并尽力执行 rDNS。rDNS 无 PTR／NXDOMAIN 或字段不完整不变成 Provider error；adapter 自身返回错误才产生 `ipinfo.error.v1`。

### 6.3 Provider error

```json
{
  "protocol_version": "1.0",
  "message_type": "ipinfo.error.v1",
  "request_id": "019b...",
  "error": {"code": "provider_error", "message": "the provider lookup failed"}
}
```

线上 error message 使用脱敏的固定描述，不回传上游 URL、API key 或原始响应。Hub 以独立 error 类型区分：

- **Provider error**：Provider 明确报告内部／上游执行失败；
- **Unavailable**：未注册、未连接、通道关闭、背压或协议会话不可用；
- **Deadline／cancellation**：本次事件预算耗尽或调用方取消；
- **Not found**：正常 null result，不是 error。

## 7. 多实例注册与均衡分流

### 7.1 分组与可用集合

动态 registry 以 `provider_name` 分组，每个实例保存控制连接 key、实例名和当前 Peer。每次查询只从 **DataChannel 当期已连接** 的实例中选择；没有已连接实例时立即返回 Unavailable。

实例执行失败不会将其从后续快照中剔除。若之后仍处于 connected 状态，它仍可被独立查询选中；连接状态变化由 WebRTC 生命周期自然更新。

### 7.2 Rendezvous hashing

选择 key 是规范化后的查询 IP。IP 具有高基数，适合在大量独立查询中形成近似均匀分布。对每个候选实例计算：

```text
score = SHA-256(provider_name + "\x00" + canonical_ip + "\x00" + instance_identity)
选择 score 最大的实例
```

该策略具有以下语义：

- 同一逻辑组和同一 IP 在候选集合不变时稳定命中同一实例，有利于缓存；
- 大样本下近似均匀，不依赖 Go map 遍历顺序；
- 增删实例时只重映射部分 key，避免简单 modulo 导致全量抖动；
- 它是确定性散列分流，不承诺每个小区间严格 50／50；
- 选中后失败 **不换下一实例、不重试**，否则会把一次独立查询放大成多次上游调用。

`GetRegisteredAdapterNames` 返回排序后的逻辑组名，供 `/api/ip-query/providers` 和手动调试使用。

## 8. Hub enrichment

### 8.1 统一入口

在 Hub 接收 `probe.event.v1` 的边界执行 enrichment，`agentexec` 的持久化 Task 事件与各访问适配器因而共享同一行为：

1. 解码 Agent 原始 `PingEvent`；
2. 浅拷贝事件及要修改的 reply／tracker 数据，避免改写共享快照；
3. 创建一个 `context.WithTimeout(parent, configuredTimeout)`，默认 1s；
4. 对事件内实际存在的 peer IP 调用所选逻辑 Provider；
5. 在 deadline 内写回 rDNS、`PeerIPInfo` 及兼容的 ASN／ISP／location／Exact 字段；
6. 无论是否成功，都继续交付原事件。

一个事件共享一个总 deadline，不是每个 reply、IPInfo 和 rDNS 各获得 1s。没有 reply 的 timeout 事件、错误事件和不包含 IP 的 DNS／HTTP 事件不产生无意义查询。

Task adapter 同步扩展持久化 `ProbeReply`，保留 location、region、country 以及显式 latitude／longitude，避免 raw event 已 enrich 而 TaskEvent 又丢字段。

### 8.2 尽力而为与日志

| 情形 | 事件是否继续 | 是否重试 | Hub enrichment 日志 |
|---|---|---|---|
| 正常返回完整／部分字段 | 是 | 否 | 无 |
| 明确未命中／null result | 是 | 否 | 无 |
| Provider 未注册或 DataChannel 未开 | 是 | 否 | 无 |
| ICE restart、DTLS／DataChannel 失败、背压 | 是 | 否 | 无 |
| 超过事件 deadline | 是 | 否 | 无 |
| Provider 明确返回 provider_error | 是 | 否 | 每个事件至多一条脱敏日志 |

Hub 配置：

```text
--ipinfo-provider-name=auto
--ipinfo-enrichment-timeout=1s
```

超时必须大于零；未配置 Provider 或逻辑组不存在时快速跳过。enrichment 不写入 Task 主 error，也不把警告刷到每个正常缺字段事件。

## 9. 软件 Provider 与 CLI

### 9.1 `globalping ipinfo register`

该子命令在独立进程中组合：

- 原有 MaxMind、IPInfo Lite、IP2Location、IPRegistry、DN42 adapters；
- 原有 cache 与 auto route，包括私有地址处理；
- 本地 rDNS resolver；
- `provider_name`（默认 `auto`）与实例 `node_name`；
- WSS／QUIC、JWT／mTLS、server name／CA、heartbeat；
- 空 ICE 配置与 IPInfo offerer。

运行方式：

```shell
globalping ipinfo register \
  --hub-url=https://ping2.sh \
  --server-address=wss://ping2.sh/api/ws \
  --provider-name=auto \
  --node-name=ipinfo-vie1-a \
  --maxmind-city-mmdb=/mmdb/GeoLite2-City.mmdb \
  --maxmind-asn-mmdb=/mmdb/GeoLite2-ASN.mmdb
```

`--node-name` 缺省时生成随机实例名。多个进程可使用相同 `provider_name` 水平扩展。Agent 不再接受这些 adapter 参数。

### 9.2 `globalping ipinfo query`

```shell
globalping ipinfo query \
  --hub-url=https://ping2.sh \
  --provider=auto \
  1.1.1.1 8.8.8.8
```

命令经现有认证习惯调用 Hub `/api/ip-query/query`，输出每个 `(provider, ip)` 的结构化结果或错误。它用于调试注册、分流和上游数据，不绕过 Hub，也不创建临时 Agent。

Hub 的公共 `/api/ip-query/` 改用动态 Provider registry；`/api/proxy/maxmind`、`/api/proxy/ip2location`、`/api/proxy/ipregistry/` 等显式上游代理仍是独立功能，不与生产 enrichment 混为一谈。

## 10. 删除与迁移范围

- 删除 `AgentCmd` 的 IPInfo／GeoIP adapter、cache、search-order 和上游凭据配置；
- 删除 `LocalProbeConfig.IPInfoReg`、`PingHandler.IPInfoReg` 及 Pinger 的 adapter 调用；
- 删除 `SimplePingRequest.IPInfoProviderName` 和 backhaul wire 对应字段；
- 删除 Agent 事件路径中的 `ResolveIPInfo`／`ResolveRDNS` 调用；纯网络解析 helpers 不再属于 Agent 热路径；
- 主动探测 Task 不接受把 Provider 选择转发给 Agent 的语义，Provider 由 Hub 配置；旧 `/ping` 已删除；
- README、集成脚本和示例 profile 改为独立 `ipinfo register` 进程；历史考古文档保持 what／历史记录，不用来冒充当前 how。

## 11. 安全与资源边界

- Provider 与 Agent 共用认证入口但角色隔离，Provider 注册不能获得 probe capability；
- 上游 API 凭据只存在于 Provider 进程，不再分发到所有 Agent；
- 控制面与 DataChannel 消息均设大小上限，IP 使用 `netip.ParseAddr` 规范化；
- 单次 RPC 有调用方 deadline，pending request 在完成、取消、通道关闭时清理；
- Provider error 线上脱敏，Hub 日志不打印原始上游 error；
- rDNS、null result、缺字段和超时不形成日志风暴；
- 均衡只选择当前 connected 实例，不引入集中式健康检查或失败计数状态。

## 12. 验证矩阵

1. **Agent 纯洁性**：构造 Agent 不需要 IPInfo；请求 DTO 不含 Provider；原始事件不触发 adapter／rDNS。
2. **共享 SDP**：Provider offer=`a=setup:actpass`、Hub answer=`a=setup:passive`，label／ordered／reliable 参数正确，Provider 空 ICE、Hub 使用共享 UDPMux。
3. **真实 Pion RPC**：WSS 与 QUIC register → offer／answer → DataChannel query → result；空结果与 Provider error 正确区分。
4. **Hub enrichment**：完整字段、部分字段、null、无 Provider、未 ready、deadline、通道关闭均交付原事件；仅 provider_error 产生每个事件至多一条日志。
5. **事件模型**：TaskEvent 与 CLI／MCP 的结构化结果都包含 rDNS／location／lat／lon；Agent 原始数据不被 enrichment 覆盖。
6. **多实例均衡**：同组两个及以上实例同时查询均被选中；同 IP 稳定；无可用实例快速失败；失败不重试、不注销。
7. **生命周期**：未注册查询、offer 前查询、DataChannel 关闭后查询、替换 offer、真实控制连接注销。
8. **CLI**：`ipinfo query` 参数、认证和多 IP 输出；`ipinfo register` 独立进程真实注册与查询闭环。
9. **回归**：backhaul、Task、Hub MCP、动态 Agent、race、vet、全仓测试与二进制构建；可行时运行 MongoDB 与公网 UDPMux E2E。

公网 NAT／双栈 UDPMux、真实外部 GeoIP 服务和生产水平扩容需要另行部署验收，不能由 loopback 测试推断已经通过。

## 13. 实现结果与验证记录

### 13.1 当前实现

- `pkg/datachannel` 承载两类数据面共享的 WebRTC 生命周期；`pkg/backhaul` 与 `pkg/ipinfobackhaul` 分别实现探测和 IPInfo 业务协议。
- Agent、动态 Agent 与前端均不再传递 Provider 名称；本地 Pinger 不再调用 IPInfo／rDNS。
- Hub 在 backhaul 事件交付前执行 enrichment，先移除 Agent 自带的 enrichment 字段，防止旧实现或伪造数据绕过 Hub。超时返回不含 enrichment 的原始观测，而不是部分写入结果。
- 动态 Registry 按逻辑名称管理多个实例，rendezvous hashing 仅在 connected 集合内选择；真实控制连接关闭才注销实例。
- `ipinfo register` 支持 MaxMind、IPInfo Lite、IP2Location、IPRegistry、DN42、auto、并发安全缓存、rDNS、WSS／QUIC、JWT／mTLS 和空 ICE WebRTC；`ipinfo query` 经 Hub 输出结构化 NDJSON。
- Task `ProbeReply` 已补齐 rDNS、ASN／ISP、location、region、city、country、country code、latitude 和 longitude。

### 13.2 已执行验证

- 真实 Pion RPC：直接检查 offer=`a=setup:actpass`、answer=`a=setup:passive`；覆盖结果、null、Provider error、查询超时取消、通道关闭与后续独立查询。
- 多实例：两个真实 Provider 完成 128 次查询，两个实例均被选中且总调用次数恰为 128；同 IP 稳定。Provider error 只增加一次调用且不减少注册数；关闭 DataChannel 不注销，关闭控制连接才删除实例。
- WSS 完整闭环：临时 Agent 与软件 Provider 同时注册，动态 CLI Task 通过 Hub 持久化，TaskEvent 中的 rDNS、location、city、country 与经纬度均来自 Provider。
- QUIC 独立进程：`HUB_PUBLIC_PORT=18084 HUB_QUIC_PORT=18459 FAKE_DNS_PORT=15359 ./scripts/integration/run_integration_demo.sh`，结果为 **5 passed／0 failed／4 skipped**。`ipinfo register` 和 `ipinfo query` 实际通过；4 个跳过项均为本机未提权的 raw-socket 测试。
- `go test -race -count=1` 覆盖 datachannel、backhaul、IPInfo、Provider、enrichment、nodereg、handler、agentexec 与 CLI，全部通过；仅有既有 macOS 链接器警告。
- `go test -vet=off -count=1 ./...` 与相关包 `go vet` 全部通过。
- `./e2e/run.sh` 默认以 MemoryStore 验证 backhaul、Task 和 CLI；真实 MongoDB replica set 验证使用 `./e2e/run-mongodb.sh`，覆盖 Task/Mongo store、MCP 与真实 Hub 进程；CloudPing coturn 已移除。
- `npm run build`、`go build -o bin/globalping ./cmd/globalping` 通过；`globalping ipinfo --help` 与 `globalping ipinfo query --help` 确认命令名和参数。
- 四个 Compose profile 的 `config --quiet`、相关脚本 `bash -n`、`git diff --check` 全部通过。

### 13.3 未覆盖边界

- 未提权执行 raw-socket ICMP／TCP 集成测试，因此脚本中的 ICMP enrichment 断言已加入但未在本机实际运行；真实 Pion、WSS Task 和内存事件 enrichment 已覆盖该写入逻辑。
- 未做公网双栈 UDPMux 下的 Provider 专项验收，也未注入真实 ICE restart 或 DTLS 丢包；已用未 ready、查询超时和 DataChannel 关闭验证尽力降级。loopback E2E 不等同于公网 Provider 验收。
- 未对真实第三方 GeoIP 服务做凭据计费或可用性测试；集成使用本地 MaxMind 和可控 Provider。
- 未部署生产，也未做跨机器多实例容量测试。Compose 已支持 `--scale ipinfo=N`，但水平扩容结果需在实际部署中复核。
- 当前使用 Trickle ICE 和控制客户端断线重连模式，不承诺 ICE restart 期间零中断；失败查询不重试，也不承诺 exactly-once。
