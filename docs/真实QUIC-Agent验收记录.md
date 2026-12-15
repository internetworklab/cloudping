# 真实 QUIC Agent 部署验收记录

> 日期：2026-12-15（Asia/Shanghai）
> 代码：`2ef423bc55a972fd58bda1860c4f27ce0800c4db`
> 结果：真实 QUIC＋raw socket 验收完成；12 条测量命令成功，1 条因初始 resolver 配置失败并在修正后重试成功
> 数据：13 个 Task、50 个持久化事件；全部 Task `completed`，所有事件流连续
> 清理：agent、hub、独立数据库、临时证书和 token 均已清理

## 1. 验收范围与结论

本次不是 `taskmock`，也不是 `pkg/agentexec` 中的 HTTP mock agent 测试，而是：

- 在 macOS 宿主运行真实 hub 和 CLI。
- 在 Linux/arm64 Docker 容器中运行真实 `globalping agent`，容器具有 `NET_RAW`。
- agent 使用 JWT-over-QUIC 注册，hub 再通过同一 QUIC 连接调用 agent `/simpleping`。
- CLI 使用新 `/v1` Task API，分别强制 WebRTC DataChannel 和 NDJSON；WebRTC 客户端没有配置 ICE servers。
- 事件写入真实 MongoDB 8.0 单节点 replica set，而不是内存 Store。
- 目标包含 IPv4 字面量、IPv6 字面量、本地域名、公网 IPv4 和公网域名。

结论：上述路径真实可用。公网 IPv6、TURN/NAT、多个真实 agent、多 hub、lease/failover 和连续 MTR 不在本次通过范围内。

## 2. 环境与拓扑

| 项目 | 实际环境 |
|---|---|
| 宿主 | Darwin 24.6.0，arm64（Apple Silicon） |
| Go | `go1.25.12 darwin/arm64` |
| Docker | Client/Server `29.6.2`，Compose `v5.3.1`，Docker Desktop aarch64 |
| 证书工具 | LibreSSL `3.3.6` |
| hub/CLI | 当前源码构建的 darwin/arm64 二进制 |
| agent | 当前源码交叉构建的静态 linux/arm64 二进制 |
| agent 镜像 | 本地 `golang:1.25`，显式 `--cap-add=NET_RAW` |
| MongoDB | 既有 `mongo:8.0` 单节点 replica set，数据库 `cloudping_quic_acceptance` |
| hub 公共 API | `127.0.0.1:18084` |
| hub JWT QUIC | `:18450` |
| source | `quic-linux-arm64` |
| GeoIP | 本地 MaxMind MMDB；外部 IPInfo provider 关闭 |
| 宿主机提权 | 未使用 sudo 或 setuid |
| WebRTC ICE | hub server/client ICE 配置均为空；CLI 使用空 client ICEServers；未使用公网 STUN/TURN |

```text
macOS CLI ──HTTP/WebRTC/NDJSON──> macOS hub ──QUIC /simpleping──> Linux agent（NET_RAW）
                                   │
                                   └──MongoDB 8.0 单节点 replica set

agent 容器内目标：127.0.0.1、::1、localhost
agent 经 Docker/宿主机出口目标：1.1.1.1、one.one.one.one
```

## 3. 构建、证书和身份准备

### 3.1 构建

实际执行：

```bash
./buildversion.sh
go build -o bin/globalping ./cmd/globalping
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build \
  -o bin/globalping-linux-arm64 ./cmd/globalping
```

`buildversion.sh` 在 macOS 上仍打印既有的 `date: illegal option -- -` 警告，但版本戳和两次构建均成功：

```text
HEAD: 2ef423bc55a972fd58bda1860c4f27ce0800c4db
branch: master
bin/globalping:             Mach-O 64-bit executable arm64
bin/globalping-linux-arm64: ELF 64-bit LSB executable, ARM aarch64, statically linked
```

### 3.2 一次性材料

在工作区临时目录 `.ai/tmp/quic-acceptance/` 中生成：

- 一天有效的临时 CA 和 hub server 证书；hub 名称为 `cloudping-hub.internal`。
- 随机 32 字节 JWT secret，不进入文档。
- `agent:quic-acceptance` 和 `cli:quic-acceptance` 两个一小时 token，不进入文档。
- agent 只挂载自己的 token 文件和 CA；没有挂载 hub 私钥或 JWT secret。

这些文件已在验收结束后全部删除。

## 4. 实际启动命令

### 4.1 MongoDB

复用既有脚本：

```bash
./e2e/start-mongodb.sh
```

实际 URI：

```text
mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true
```

### 4.2 hub

最终使用的启动命令如下。`JWT_SECRET` 从临时文件读入环境，值没有写入日志或本文：

```bash
CLOUDPING_MONGODB_URI='mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true' \
./bin/globalping hub \
  --server-cert=.ai/tmp/quic-acceptance/certs/peer.pem \
  --server-cert-key=.ai/tmp/quic-acceptance/certs/peer-key.pem \
  --peer-ca=.ai/tmp/quic-acceptance/certs/ca.pem \
  --public-http-listen-address=127.0.0.1:18084 \
  --jwt-quic-listen-address=:18450 \
  --jwt-auth-secret-from-env=JWT_SECRET \
  --allow-anonymous=false \
  --resolver-address= \
  --min-pkt-interval=20ms \
  --max-pkt-timeout=2s \
  --upstream-ip2loc-api-endpoint= \
  --upstream-ipregistry-apiendpoint= \
  --dn42-ip2location-api-endpoint= \
  --mongodb-database=cloudping_quic_acceptance \
  --task-executor=agent
```

第一次启动曾使用 `--resolver-address=127.0.0.11:53`，导致第 10 项公网域名测量失败；最终命令改为空值，让 agent 使用容器默认 resolver。失败和重试均保留在第 7 节。

### 4.3 真实 agent

实际容器启动命令：

```bash
docker run --rm \
  --name cloudping-quic-acceptance-agent \
  --cap-add NET_RAW \
  --mount type=bind,src="$PWD/bin/globalping-linux-arm64",dst=/usr/local/bin/globalping,readonly \
  --mount type=bind,src="$PWD/.ai/tmp/quic-acceptance/certs/ca.pem",dst=/certs/ca.pem,readonly \
  --mount type=bind,src="$PWD/.ai/tmp/quic-acceptance/agent-token",dst=/run/secrets/agent-token,readonly \
  --mount type=bind,src="$PWD/GeoLite2-City.mmdb",dst=/mmdb/GeoLite2-City.mmdb,readonly \
  --mount type=bind,src="$PWD/GeoLite2-ASN.mmdb",dst=/mmdb/GeoLite2-ASN.mmdb,readonly \
  golang:1.25 \
  /usr/local/bin/globalping agent \
    --quic-server-address=host.docker.internal:18450 \
    --server-name=cloudping-hub.internal \
    --peer-ca=/certs/ca.pem \
    --jwt-token-from-file=/run/secrets/agent-token \
    --node-name=quic-linux-arm64 \
    --country-code=ZZ \
    --city-name=Acceptance \
    --asn=AS64500 \
    --isp='Local Test Network' \
    --maxmind-city-mmdb=/mmdb/GeoLite2-City.mmdb \
    --maxmind-asn-mmdb=/mmdb/GeoLite2-ASN.mmdb \
    --ipinfo-provider-search-order=maxmind \
    --ipregistry-api-endpoint= \
    --ip2location-api-endpoint= \
    --ipinfo-lite-api-endpoint= \
    --dn42-ip2location-api-endpoint=
```

第一次 agent 命令漏掉了 `--jwt-token-from-file`，QUIC/TLS 虽已建连，但 hub 以 `token string is nil` 拒绝注册。补上参数后注册成功；没有通过关闭认证绕过错误。

## 5. Source 注册验收

命令：

```bash
CLOUDPING_JWT_TOKEN='<cli-token>' ./bin/globalping cli \
  --hub-url=http://127.0.0.1:18084 sources ls
```

输出：

```text
SOURCE            COUNTRY  CITY        ASN      CAPABILITIES
quic-linux-arm64  ZZ       Acceptance  AS64500  ping,dns,http,udp,tcp,pmtu
```

hub/agent 日志同时出现真实 QUIC connection、register 和后续 `/simpleping` request stream。hub 重启后，agent 自动重连，source 再次出现在列表中。

## 6. 测量矩阵摘要

以下输出省略每条命令都相同的 `.env` 加载和版本戳两行日志，其余 CLI 输出按实际结果记录。RTT 是本次环境的单次结果，不是性能基线。

| 编号 | 工具 | 目标 | 地址类型 | CLI→hub 通道 | 结果 |
|---:|---|---|---|---|---|
| 1 | Ping | `127.0.0.1` | IPv4 字面量，容器回环 | WebRTC | 2/2，0% loss |
| 2 | Ping | `::1` | IPv6 字面量，容器回环 | WebRTC | 2/2，0% loss |
| 3 | Ping | `localhost` | 本地域名 → `127.0.0.1` | NDJSON | 2/2，0% loss |
| 4 | Traceroute | `127.0.0.1` | IPv4 字面量 | WebRTC | 1 跳 |
| 5 | Traceroute | `::1` | IPv6 字面量 | NDJSON | 1 跳 |
| 6 | Traceroute | `localhost` | 本地域名 → `127.0.0.1` | auto | 1 跳 |
| 7 | MTR | `localhost` | 本地域名，2 轮 | WebRTC | 1 跳，0% loss |
| 8 | MTR | `::1` | IPv6 字面量，2 轮 | NDJSON | 1 跳，0% loss |
| 9 | Ping | `1.1.1.1` | 公网 IPv4 字面量 | WebRTC | 2/2，0% loss |
| 10 | Ping | `one.one.one.one` | 公网域名 | NDJSON | 初始 resolver 失败 |
| 11 | Ping | `one.one.one.one` | 公网域名 → `1.1.1.1` | NDJSON | 修正后 2/2，0% loss |
| 12 | Traceroute | `1.1.1.1` | 公网 IPv4 | WebRTC | 2 跳到达目标 |
| 13 | MTR | `one.one.one.one` | 公网域名，2 轮 | NDJSON | 2 跳均 0% loss |

`auto` 项只表示使用自动传输策略；其余明确标记 WebRTC 或 NDJSON 的项目都是强制该通道后成功返回。

## 7. 实际命令与 CLI 输出

以下命令均先设置：

```bash
export CLOUDPING_JWT_TOKEN='<cli-token>'
export CLOUDPING_HUB_URL='http://127.0.0.1:18084'
```

### 7.1 Ping：IPv4 字面量回环

```bash
globalping cli ping --source=quic-linux-arm64 \
  --transport=webrtc -c 2 -i 50ms -W 500ms 127.0.0.1
```

```text
PING 127.0.0.1 from quic-linux-arm64
28 bytes from localhost (127.0.0.1): icmp_seq=1 ttl=64 time=0.750 ms
28 bytes from localhost (127.0.0.1): icmp_seq=2 ttl=64 time=0.389 ms

--- 127.0.0.1 ping statistics from quic-linux-arm64 ---
2 packets transmitted, 2 received, 0.0% packet loss
round-trip min/avg/max/stddev = 0.389/0.569/0.750/0.181 ms
```

### 7.2 Ping：IPv6 字面量回环

```bash
globalping cli ping --source=quic-linux-arm64 \
  --transport=webrtc -6 -c 2 -i 50ms -W 500ms ::1
```

```text
PING ::1 from quic-linux-arm64
48 bytes from localhost (::1): icmp_seq=1 ttl=64 time=0.739 ms
48 bytes from localhost (::1): icmp_seq=2 ttl=64 time=0.208 ms

--- ::1 ping statistics from quic-linux-arm64 ---
2 packets transmitted, 2 received, 0.0% packet loss
round-trip min/avg/max/stddev = 0.208/0.473/0.739/0.265 ms
```

### 7.3 Ping：本地域名

```bash
globalping cli ping --source=quic-linux-arm64 \
  --transport=ndjson -4 -c 2 -i 50ms -W 500ms localhost
```

```text
PING localhost from quic-linux-arm64
28 bytes from localhost (127.0.0.1): icmp_seq=1 ttl=64 time=0.400 ms
28 bytes from localhost (127.0.0.1): icmp_seq=2 ttl=64 time=0.546 ms

--- localhost ping statistics from quic-linux-arm64 ---
2 packets transmitted, 2 received, 0.0% packet loss
round-trip min/avg/max/stddev = 0.400/0.473/0.546/0.073 ms
```

### 7.4 Traceroute：IPv4 字面量回环

```bash
globalping cli traceroute --source=quic-linux-arm64 \
  --transport=webrtc --max-hops=3 -i 50ms -W 500ms 127.0.0.1
```

```text
traceroute to 127.0.0.1 from quic-linux-arm64, 3 hops max
 1  localhost (127.0.0.1)  0.946 ms
```

### 7.5 Traceroute：IPv6 字面量回环

```bash
globalping cli traceroute --source=quic-linux-arm64 \
  --transport=ndjson -6 --max-hops=3 -i 50ms -W 500ms ::1
```

```text
traceroute to ::1 from quic-linux-arm64, 3 hops max
 1  localhost (::1)  0.535 ms
```

### 7.6 Traceroute：本地域名，自动传输

```bash
globalping cli traceroute --source=quic-linux-arm64 \
  --transport=auto -4 --max-hops=3 -i 50ms -W 500ms localhost
```

```text
traceroute to localhost from quic-linux-arm64, 3 hops max
 1  localhost (127.0.0.1)  0.502 ms
```

### 7.7 MTR：本地域名，两轮

```bash
globalping cli mtr --source=quic-linux-arm64 \
  --transport=webrtc -4 -c 2 -i 50ms -W 500ms --max-hops=3 localhost
```

```text
HOST: quic-linux-arm64  TARGET: localhost
  Hop                         Loss%   Snt    Last     Avg    Best    Wrst
   1.|-- localhost (127.0.0.1)    0.0%     2   3.155   1.816   0.478   3.155
```

### 7.8 MTR：IPv6 字面量，两轮

```bash
globalping cli mtr --source=quic-linux-arm64 \
  --transport=ndjson -6 -c 2 -i 50ms -W 500ms --max-hops=3 ::1
```

```text
HOST: quic-linux-arm64  TARGET: ::1
  Hop                         Loss%   Snt    Last     Avg    Best    Wrst
   1.|-- localhost (::1)         0.0%     2   0.316   0.358   0.316   0.400
```

### 7.9 Ping：公网 IPv4 字面量

```bash
globalping cli ping --source=quic-linux-arm64 \
  --transport=webrtc -c 2 -i 100ms -W 1s 1.1.1.1
```

```text
PING 1.1.1.1 from quic-linux-arm64
28 bytes from 1.1.1.1: icmp_seq=1 ttl=63 time=221.838 ms
28 bytes from 1.1.1.1: icmp_seq=2 ttl=63 time=211.311 ms

--- 1.1.1.1 ping statistics from quic-linux-arm64 ---
2 packets transmitted, 2 received, 0.0% packet loss
round-trip min/avg/max/stddev = 211.311/216.575/221.838/5.264 ms
```

### 7.10 Ping：公网域名，初始 resolver 配置失败

```bash
globalping cli ping --source=quic-linux-arm64 \
  --transport=ndjson -4 -c 2 -i 100ms -W 1s one.one.one.one
```

```text
PING one.one.one.one from quic-linux-arm64
Probe error: the agent reported a probe setup or execution error

--- one.one.one.one ping statistics from quic-linux-arm64 ---
1 packets transmitted, 0 received, 100.0% packet loss
```

没有删除或改写这条失败记录。诊断见第 8 节。

### 7.11 Ping：公网域名，修正 resolver 后重试

使用与第 10 项相同的命令：

```text
PING one.one.one.one from quic-linux-arm64
28 bytes from one.one.one.one. (1.1.1.1): icmp_seq=1 ttl=63 time=267.938 ms
28 bytes from one.one.one.one. (1.1.1.1): icmp_seq=2 ttl=63 time=215.168 ms

--- one.one.one.one ping statistics from quic-linux-arm64 ---
2 packets transmitted, 2 received, 0.0% packet loss
round-trip min/avg/max/stddev = 215.168/241.553/267.938/26.385 ms
```

### 7.12 Traceroute：公网 IPv4

```bash
globalping cli traceroute --source=quic-linux-arm64 \
  --transport=webrtc --max-hops=6 -i 50ms -W 700ms 1.1.1.1
```

```text
traceroute to 1.1.1.1 from quic-linux-arm64, 6 hops max
 1  192.168.254.1  0.353 ms
 2  one.one.one.one. (1.1.1.1)  211.672 ms
```

### 7.13 MTR：公网域名，两轮

```bash
globalping cli mtr --source=quic-linux-arm64 \
  --transport=ndjson -4 -c 2 -i 50ms -W 700ms --max-hops=6 one.one.one.one
```

```text
HOST: quic-linux-arm64  TARGET: one.one.one.one
  Hop                         Loss%   Snt    Last     Avg    Best    Wrst
   1.|-- 192.168.254.1           0.0%     2   0.288   0.349   0.288   0.410
   2.|-- one.one.one.one. (1.1.1.1)    0.0%     2 211.620 212.217 211.620 212.815
```

## 8. 失败诊断与修正

### 8.1 配置问题，不隐藏为网络超时

第 10 项失败后，容器内系统解析可以成功：

```bash
docker exec cloudping-quic-acceptance-agent getent ahostsv4 one.one.one.one
```

```text
1.1.1.1         STREAM one.one.one.one
1.1.1.1         DGRAM
1.1.1.1         RAW
```

兼容 `/ping` 诊断返回的实际错误为：

```text
failed to lookup IP: lookup one.one.one.one on 192.168.65.7:53:
read udp 127.0.0.1:49170->127.0.0.11:53: read: connection refused
```

再在同一个真实 agent 容器中用 Go 交叉检查：

```text
custom=[] err=lookup one.one.one.one on 192.168.65.7:53:
read udp 127.0.0.1:44501->127.0.0.11:53: read: connection refused
default=[1.1.1.1] err=<nil>
```

因此根因是验收时显式指定的 `127.0.0.11:53` 在该容器 Go resolver 路径中不可用，不是“公网域名超时”，也不是 executor 不支持域名。将 hub 的 `--resolver-address` 改为空后，agent 使用容器默认 resolver，第 11 项重试成功。

生产 CLI 的公共事件只显示结构化 `agent_probe_error`，没有持久化原始诊断字符串；第 8 节内容来自本次受控、无秘密的诊断接口和容器日志。

### 8.2 其他启动修正

- 第一次 hub QUIC 绑定 `127.0.0.1`，容器无法经 `host.docker.internal` 访问，改为 `:18450`。
- 第一次 agent 启动漏掉 token 文件参数，hub 拒绝注册；补 `--jwt-token-from-file` 后成功，未关闭认证。
- Mongo 校验脚本初次用 JavaScript 严格比较 BSON 数值类型，显示 13 个“不连续”；改为 `Number(...)` 归一化后实际结果为 0。最终采用修正后的校验输出。

## 9. MongoDB 持久化验收

执行真实 Mongo 查询，汇总 Task、事件、状态、序号和错误：

```text
TASK_COUNT=13
EVENT_COUNT=50
COMPLETED_COUNT=13
NON_COMPLETED_COUNT=0
AGENT_EVENT_ID_PRESENT=0
NON_CONTIGUOUS_TASK_STREAMS=0
```

按创建顺序的实际 Task：

```text
e9df19be-17d1-41d8-8c80-c9c042d2982d | ping | completed | 127.0.0.1 | rounds_or_count=2 | last_event_seq=4
4a788716-9289-4bd7-8e6d-9140c255ef80 | ping | completed | ::1 | rounds_or_count=2 | last_event_seq=4
c1f7a527-0126-4c2e-8e7b-5de016d4c9e2 | ping | completed | localhost | rounds_or_count=2 | last_event_seq=4
8b3f3e9e-fe35-4397-9e34-4dcbae2ea34f | traceroute | completed | 127.0.0.1 | rounds_or_count=1 | last_event_seq=3
5b2e82d1-29c3-46f7-a8e7-13a7f1ef6464 | traceroute | completed | ::1 | rounds_or_count=1 | last_event_seq=3
987948ec-216a-48ea-bcc0-87fcda69bb00 | traceroute | completed | localhost | rounds_or_count=1 | last_event_seq=3
ba0355ba-dc51-412c-9592-f375b1dcc94a | traceroute | completed | localhost | rounds_or_count=2 | last_event_seq=4
2680ceb1-2506-46a2-a694-76958d26eb02 | traceroute | completed | ::1 | rounds_or_count=2 | last_event_seq=4
7eb1fe31-15d4-43fd-9baf-9ea1178b5daf | ping | completed | 1.1.1.1 | rounds_or_count=2 | last_event_seq=4
92158ad6-7a78-48e4-bc67-96bbbbd1531c | ping | completed | one.one.one.one | rounds_or_count=2 | last_event_seq=3
11535ca1-72d9-452e-887a-8561941da0db | ping | completed | one.one.one.one | rounds_or_count=2 | last_event_seq=4
b0229869-4682-4573-84dc-bf013359c976 | traceroute | completed | 1.1.1.1 | rounds_or_count=1 | last_event_seq=4
451afa1e-2d52-46cb-b3a2-84afbb67e17a | traceroute | completed | one.one.one.one | rounds_or_count=2 | last_event_seq=6
```

唯一的 cell 错误属于初始 resolver 失败 Task：

```text
92158ad6-7a78-48e4-bc67-96bbbbd1531c | stream_seq=2 | agent_probe_error | attribution=unknown
```

该 Task 为 `completed` 是因为错误属于 cell 级执行结果，不是 Store/state 级 Task 失败。重试创建了新的 Task，没有改写旧历史。所有旧 agent 事件的 `agent_event_id` 均为空，符合迁移期弱幂等边界。

## 10. 清理与未覆盖项

实际清理：

```bash
docker stop cloudping-quic-acceptance-agent
# 停止 hub
# 删除 cloudping_quic_acceptance 数据库
# 删除 .ai/tmp/quic-acceptance 和 linux/arm64 临时二进制
```

MongoDB/coturn 既有开发容器保留运行；独立验收数据库、证书、私钥、secret 和 token 均已删除。

本次没有覆盖：

- 公网 IPv6 目标；IPv6 仅验证容器 `::1`。
- 公网 NAT/TURN、server-side TURN 候选、多 agent、多 hub 和跨 hub 订阅。
- hub/agent 故障后的 lease 接管、Task 恢复和 exactly-once。
- 无限 MTR 的 desired-state/cancel。
- TCP Ping、DNS、HTTP 的生产 executor；它们不属于本次 Ping/Traceroute/MTR 验收范围。

自动化回归 `./e2e/run.sh`、生产 executor race 和 Mongo 集成重跑已在代码提交前通过；本文专门记录上述真实部署验收，而不是用单元测试输出替代它。
