# 统一 Ping 探测引擎设计

## 1. 目标与结论

ICMP Ping、UDP Ping 和 TCP SYN Ping 在测量模型上都是“发送探测包、匹配回包、计算 RTT 或超时”。本方案把这个共同生命周期收敛到同一个 `ProbeEngine` 和 `Tracker`，协议实现只保留报文编解码、响应关联和必要的后续动作。

统一的是调度、请求状态、定时器、RTT、重复回包、取消、资源释放和事件输出，不是把三种协议写成同一种线上报文，也不是强行用一个 raw socket 处理所有平台。

本方案不改变 Agent backhaul 或 `/api/v1` 的协议，也不扩展 DNS、HTTP 等新 Task 能力。

## 2. 推荐结构

推荐采用 **`ProbeEngine + 三个逻辑 Codec + RawPacketTransport`**：

```text
SimplePinger / TCPSYNPinger / SimpleBlockScanner
                    │
                    ▼
             ProbeEngine
         调度、count、interval、TTL/PMTU
                    │
                    ▼
               Tracker
     请求关联、RTT、timeout、去重、资源释放
                    │
        ┌───────────┼───────────┐
        ▼           ▼           ▼
   ICMP Codec   UDP Codec   TCP SYN Codec
        └───────────┼───────────┘
                    ▼
             probe.Driver
          Prepare / Send / Responses
                    │
                    ▼
           RawPacketTransport
      raw socket 收发、TTL、DF、地址与关闭
```

逻辑 Codec 不需要为了命名再增加一层类型。当前代码中的映射是：

| 逻辑组件 | 实际实现 | 职责 |
| --- | --- | --- |
| `ProbeEngine` | `pkg/probe/engine.go` | 每个目标一套顺序调度；有限或连续任务；首个解决事件推进下一次请求 |
| `Tracker` | `pkg/probe/tracker.go` | 所有协议共用的请求表、定时器、RTT、重复回复、保留窗口和释放 |
| ICMP/UDP Codec | `pkg/raw` 的 transceiver、parser 与 `pkg/probe/rawtransport/icmp.go` | Echo/UDP 报文、ICMP 错误内嵌原包解析、Seq 关联 |
| TCP SYN Codec | `pkg/tcping` 与 `pkg/probe/rawtransport/tcp.go` | SYN 构造、SYN-ACK 解析、四元组和 ACK 关联、RST |
| `RawPacketTransport` | `pkg/raw`、`pkg/tcping` 的 raw socket 实现 | 实际网络 I/O；不为统一而引入 AF_PACKET/pcap |
| 对外适配 | `pkg/pinger` | 地址解析、TTL/PMTU 规划、限速、指标和旧事件模型转换 |

`probe.Driver` 是 Codec 与传输之间的窄接口：

```go
type Driver interface {
    Prepare(Request) (Prepared, error)
    Send(context.Context, Prepared) (time.Time, error)
    Responses() <-chan Response
    Errors() <-chan error
    Close() error
}
```

## 3. 核心流程

### 3.1 先关联，再发送

每个请求严格按以下顺序执行：

1. `NextRequest` 生成序号、TTL、PMTU、目标和超时。
2. `Driver.Prepare` 完成协议编解码、源端口预留和关联键生成，但不发报。
3. `Tracker.MarkSent` 先登记请求，但不启动超时定时器。
4. `Driver.Send` 实际发送并返回线上发送时间，Tracker 此时才启动超时定时器。
5. 回包由 Driver 解码成统一 `Response`，Tracker 根据关联键完成匹配。
6. 首个解决事件推进调度；重复回包只追加到 Track，不增加完成数，也不触发额外发包。

该顺序消除了“回包比请求登记更早到达”的竞态。发送准入有独立截止时间：限速等待超过截止时间会取消请求，不会在超时后继续发包。实际发送时间之前到达的回包先暂存，收到线上发送时间后再计算 RTT。

### 3.2 统一事件语义

- `EventReceived`：收到一个匹配响应；每个响应都可产生事件。
- `EventTimeout`：请求在截止时间前未解决。
- `Event.First`：只有第一次响应或超时使请求从 pending 变为 resolved 时为 `true`。
- `Track`：包含请求、线上发送时间、全部回复、每条 RTT、对端、LastHop、PMTU 和 timeout 状态。
- `RTT = ReceivedAt - SentAt`；使用 Driver 返回的实际发送时间，而不是调度开始时间。

正向有限任务按 unique resolved 数量完成。负数 count 表示连续任务。多个目标仍由不同 Engine 并发执行；单个目标内采用顺序探测，避免把协议状态机和并发调度混在一起。

CIDR 扫描需要大量并发在途请求，因此 `SimpleBlockScanner` 直接复用同一个 `Tracker`，不强行套用单目标 Engine 的顺序调度。

## 4. 协议差异如何收敛

### 4.1 ICMP

- IPv4 使用 ICMP raw socket，IPv6 使用 ICMPv6 raw socket。
- Echo ID/Seq 是请求关联信息。
- Echo Reply 直接提供 Seq；Time Exceeded、Destination Unreachable 等错误从 ICMP 内嵌的原始 IP/ICMP 包恢复 Seq。
- 保留 TTL、AutoTTL、DF/PMTU、随机 payload、重复回复和中间节点回复语义。

### 4.2 UDP

- 与 ICMP 共用 transceiver 和 Tracker。
- UDP 头包含源端口和目的端口；ICMP 错误通常只需携带原始 IP 头后的前 8 字节，正好覆盖完整 UDP 头。
- 当前实现以 `base_port + seq` 形成目的端口，从 ICMP 错误内嵌的原始 UDP 头恢复 Seq，不依赖可能缺失的 payload cookie。
- Port Unreachable、Time Exceeded 等只作为协议观测，不在 Engine 内硬编码成统一的“开放/关闭”结论。

### 4.3 TCP SYN

- `Prepare` 完成路由源 IP 选择、临时源端口预留和 SYN 序列化。
- 请求关联键由本机 IP/端口、目标 IP/端口以及期望的 `Ack = initial_seq + 1` 组成。
- 仅 SYN-ACK 参与成功匹配；RST 不会被当作成功响应。
- 匹配成功后，`Response.OnMatched` 从统一 Track 取出原始 receipt，发送 RST 并释放源端口。
- 不完成三次握手，不建立 TCP 字节流。
- IPv4 与 IPv6 都使用请求生成的 TCP Seq；IPv6 不再使用固定值。

## 5. 定时器与资源生命周期

`Prepared` 可以携带一个幂等 `Release`。它在以下路径执行且只执行一次：

- 首个匹配响应；
- 请求超时；
- 发送失败后的取消；
- Engine/Tracker 关闭。

首个解决后，Track 在保留窗口内继续接收重复回复，随后清理。重复回复不重复释放资源，也不重复执行 TCP RST。

Tracker 的事件通道有关闭所有权。生产端只写入有序内部队列，不直接阻塞在有界消费通道上；分发保持 FIFO 且可被取消，满缓冲不会使状态处理或 Close 自锁。关闭时先取消上下文，再阻止新的事件写入，停止定时器、释放剩余资源并关闭通道，避免 send-on-closed-channel 和退出后残留。Driver 通道关闭时，Engine 会先解决未决请求并排空最终事件，不直接丢弃；待处理状态与队列中事件都计入 Pending。

扫描器正常退出时先等待在途请求结算，再等待全部生产者退出，最后关闭输出通道；重复回包不会触发提前关闭。取消等待、扫描间隔和限速转发都可被同一个上下文打断，不依赖无法取消的 `sync.WaitGroup` 或后台上下文。

TCP 收包采用同步 `MatchPacket` 解码，不再为每个 Driver 创建一个无法独立取消的过滤 goroutine。

## 6. 为什么不是单个 AF_PACKET socket

gopacket 负责 framing/parsing 很合适，但抓包和 raw socket 是两件不同的事。当前方案保留已经验证的 IPv4/IPv6 raw socket 薄层，原因是：

- raw IP socket 的协议过滤和 IPv4/IPv6 控制消息仍有平台差异；
- AF_PACKET 还引入网卡选择、多宿主路由、BPF 和平台适配；
- 当前主要重复成本在生命周期和状态机，而不是 socket 数量。

如果未来 profiling 证明收包分发成为瓶颈，可以在 `RawPacketTransport` 内替换为 Linux AF_PACKET/BPF，不影响 Engine、Tracker 或上层事件契约。

## 7. 对外兼容性

- `pinger.Pinger` 与 `PingEvent` 保持不变。
- ICMP/UDP 仍输出 `raw.ICMPTrackerEntry`；该类型移到 `pkg/raw/entry.go`，只承担结果展示，不再附带私有 Tracker。
- TCP 仍输出 `tcping.TrackerEvent`，上层 enrichment 不需要修改。
- 旧 `raw.ICMPTracker` 和 `tcping.Tracker` 已删除。
- 发送指标和限速仍由现有 Pinger 配置接入，协议 Driver 不接触 Prometheus。

## 8. 验证策略

### 无权限单元测试

- 三种协议运行同一组 Engine 用例：回复、重复回复、超时、完成和资源释放。
- 虚拟时钟验证 RTT、timeout、定时器停止、保留窗口和清理。
- TCP 关联测试覆盖四元组、ACK 不匹配、RST 排除和 IPv6 Seq/checksum。
- TCP Driver 使用虚拟 Sender 验证 SYN-ACK 匹配后调用 RST。
- 保留原有 GetIO 初始化失败退出回归测试。

### 回归验证

- `pkg/probe/...`、`pkg/raw`、`pkg/tcping`、`pkg/pinger`、`pkg/enrichment`、`pkg/agentexec` 的普通测试、race 和 vet。
- 全仓编译及相关上层测试，确认旧结果模型和 backhaul 调用未破坏。

真实 raw socket 仍需要相应系统权限，单元测试不冒充公网 ICMP、UDP 或 TCP 测量验收。已在隔离 Docker 网络中完成真实传输验收：MongoDB replica set、Hub、带最小 `NET_RAW` 能力的 probe agent、CLI 和 TCP sink 运行成功，ICMP Ping、UDP Ping、ICMP Traceroute、TCP SYN Ping 全部通过；同时验证了 Source 注册、Task 创建和事件读取。该结果只覆盖本地容器，不延伸为公网 NAT 或生产部署结论。

后续统一 Task 接入已复用这里的 TCP 底层：`kind=ping`＋`l4_packet_type=tcp`，结果转换为 `probe.tcp.result.v1` 并进入 Ping 矩阵。新版自动化覆盖生产 executor、CLI 双通道、MCP、Keyframe 与显式取消；真实 Linux 容器和 Chrome 验收另覆盖直接 API、TUI、官方 MCP SDK 及 Web 结果/恢复/停止。Firefox 空候选兼容问题在通用 Web 信令层修复，不属于 TCP Codec 的协议差异。

## 9. 后续演进边界

- 若确需固定周期、多个在途请求，可扩展 Engine 的调度策略，Tracker 无需修改。
- 若需支持 UDP 应用层主动回复，应在 UDP Codec 增加相应解析和语义，不改变现有 ICMP 错误匹配。
- 若需统一 TCP connect 探测，应作为新的 Codec/结果类型，不复用 SYN-ACK 语义。
- AF_PACKET/pcap 仅作为可替换的传输优化，不作为上层架构依赖。
