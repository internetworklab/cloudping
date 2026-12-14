# 可数据化配置路线与 ICE Servers

> 日期：2026-12-14
> 本期范围：只实现 MongoDB 中的 server-side / client-side ICE servers。
> 状态：ICE servers 已实现并完成本地 coturn relay-only 验证；其他项目均为路线，不表示已经实现。

## 1. 目标与边界

CloudPing 的运行配置不应永远分散在 CLI flag、环境变量、部署 YAML 和前端常量中。适合数据化的配置应逐步进入 MongoDB，由 hub 在启动时读取、校验并使用；前端需要的配置由 hub 按安全边界下发，而不是复制到前端构建产物。

有两类配置不属于这个目标的“全部入库”：

1. **bootstrap 配置**：MongoDB URI、数据库名、配置加密密钥等必须在读取数据库之前获得，仍由 CLI 环境或 secret manager 提供。
2. **进程与部署拓扑**：容器端口发布、镜像、系统 cgroup、宿主机网络命名空间等仍属于部署系统，不必为了“数据化”而形成第二套编排器。

配置进入数据库不等于可以绕过启动校验。无效配置应使相关 hub 启动失败并给出不包含秘密值的错误，不能静默回退到不安全默认值。

## 2. 数据化顺序

以下按实现和迁移难度从低到高排序。顺序同时考虑结构复杂度、秘密处理、运行一致性和对既有部署的影响。

| 顺序 | 配置组 | 典型内容 | 当前状态 | 主要难点 |
|---:|---|---|---|---|
| 1 | ICE servers | server/client STUN/TURN、username、credential、client origins | **本期已实现** | 凭据保护、Origin 过滤、NAT 实测 |
| 2 | WebRTC/流订阅限制 | signaling timeout、heartbeat、bufferedAmount 高低水位、session/队列上限 | 未实现 | 数值校验、慢消费者一致性 |
| 3 | Task 与事件配额 | 最大 cells/count、默认 interval/timeout、事件大小、分页上限 | 未实现 | 与现有常量统一、创建时和运行时一致 |
| 4 | Probe 执行默认值 | 最小包间隔、最大 timeout、包数钳制、HTTP body clamp | 未实现 | 不同 probe kind 的语义和 agent 兼容 |
| 5 | Controller 调度策略 | lease TTL/heartbeat、最大运行/暂停时间、重试和恢复参数 | 未实现 | 多 hub 一致性、fencing、故障接管 |
| 6 | 公共读取与限流策略 | 滑动窗口、Task/RTC 创建配额、匿名访问上限 | 未实现 | 分布式限流、owner 维度、动态更新 |
| 7 | 目标安全策略 | respond-range、目标 CIDR、匿名/visitor 策略、探测协议开关 | 未实现 | SSRF 安全、变更审计、灰度与默认拒绝 |
| 8 | 上游服务与 resolver | 默认 resolver、IPInfo/MRT endpoint、缓存有效期、provider 顺序 | 未实现 | URL 校验、secret reference、故障切换 |
| 9 | 认证提供方与安全策略 | OIDC provider、issuer/client、AllowAnonymous、RejectVisitor、黑名单策略 | 未实现 | client secret、重定向 origin、轮换和审计 |
| 10 | TURN 短期凭据与其他 secrets | TURN REST secret、OIDC secret、API key、加密 secret envelope | 未实现 | 独立数据密钥、轮换、密文版本和访问审计 |
| 11 | TLS/mTLS 与 agent 注册策略 | 证书引用、client CA、JWT/mTLS listener 安全策略 | 未实现 | 证书轮换、启动顺序、双信任链和回滚 |
| 12 | 跨实例动态配置控制面 | revision 订阅、热加载、灰度、回滚、变更审计 | 未实现 | 原子生效、跨 hub 一致性和可观测性 |

完成每组配置时，应同时交付 schema/校验、Mongo repository、启动加载、管理入口、测试、迁移和回滚，而不是只增加一个 collection。

## 3. 本期 ICE 数据模型

模型以 MDN [`RTCPeerConnection(configuration)`](https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/RTCPeerConnection) 的 `iceServers` 为基础：

- `urls`：必填；输入兼容 string 或 string[]，存储和下发统一为 string[]。
- `username`：可选；TURN URL 存在时必填。
- `credential`：可选；TURN URL 存在时必填。
- `credentialType`：当前只支持 `password`；缺省自动补为 `password`，OAuth 明确拒绝。
- `origins`：CloudPing 扩展，仅 client-side 使用；缺省或空数组表示全局可见。

MongoDB 使用 `hub_config` collection 中的单文档：

```text
_id = "ice_servers"
schema_version = "1.0"
revision = 单调递增整数
updated_at = UTC 时间
server = [ICEServer]   // hub Pion 使用，不允许 origins
client = [ICEServer]   // 按 Origin 过滤后下发
```

单文档原子替换 server/client 两组配置，避免 hub 启动时读到一半新、一半旧的数据。每侧最多 64 项，每项最多 16 个 URL 和 64 个 origins，并限制 URL、username、credential 长度。

### 配置 JSON 示例

以下只是结构示例，不包含真实凭据：

```json
{
  "server": [
    {
      "urls": ["turn:turn.internal.example:3478?transport=udp"],
      "username": "hub-user",
      "credential": "replace-with-hub-password"
    }
  ],
  "client": [
    {
      "urls": "stun:stun.example.com:3478"
    },
    {
      "urls": [
        "turn:turn.example.com:3478?transport=udp",
        "turn:turn.example.com:3478?transport=tcp"
      ],
      "username": "browser-user",
      "credential": "replace-with-browser-password",
      "credentialType": "password",
      "origins": [
        "https://cloudping.example.com",
        "https://staging.example.com:8443"
      ]
    }
  ]
}
```

写入配置：

```bash
export CLOUDPING_MONGODB_URI='mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true'
globalping config put-ice-servers --from-file=/secure/path/ice-servers.json
```

命令只输出 revision 和条目数量，不输出 URL、username、credential 或文件内容。

## 4. Origin 匹配规则

一个 origin 是 `(scheme, host, port)` 三元组，不是字符串前缀，也不是 URL 路径：

- 只接受 `http` 和 `https`。
- 缺省端口规范化：HTTP 为 80，HTTPS 为 443。
- host 不区分大小写；DNS 名称进行 IDNA 规范化，IP 地址使用规范形式。
- 不接受 userinfo、path、query、fragment、通配符、多个 origin 或逗号拼接。
- 存储时把 origin 规范化为带明确端口的字符串，例如 `https://app.example.com:443`。

| 配置 origins | 请求 Origin | 结果 |
|---|---|---|
| 缺省或 `[]` | 任意合法 Origin、缺失或 `null` | 下发，全局项 |
| `https://app.example.com` | `https://app.example.com:443` | 匹配 |
| `https://app.example.com` | `http://app.example.com` | 不匹配，scheme 不同 |
| `https://app.example.com` | `https://app.example.com:444` | 不匹配，port 不同 |
| scoped 数组 | Origin 缺失或 `null` | 不下发 scoped 项，只保留全局项 |
| 任意 | 带 path/query 或多个 Origin header | HTTP 400 |

`Origin` 只决定配置可见性，不是认证机制。`GET /v1/rtc/ice-servers` 仍要求稳定认证 subject；非浏览器客户端可以伪造 Origin，因此 scoped 配置不能被当作独立的 TURN 授权系统。

响应具有 `Cache-Control: no-store` 和 `Vary: Origin`，格式可直接用于 `RTCPeerConnection`：

```json
{
  "ice_servers": [
    {
      "urls": ["stun:stun.example.com:3478"],
      "credentialType": "password"
    }
  ]
}
```

响应不包含 `origins`，也不会包含 server-side 数组。

## 5. 启动、更新与凭据安全

- `globalping hub` 在 MongoDB 初始化成功后加载 `hub_config.ice_servers`。
- `server` 数组只用于 hub 创建 Pion `PeerConnection`。
- `client` 数组只用于上述 HTTP 过滤下发。
- 当前是**启动时加载**，不是热更新；`put-ice-servers` 写入新 revision 后，需要重启 hub 才能使全部实例一致生效。
- 日志只记录 revision 和 server/client 数量。

本期按需求把静态 TURN password 存于 MongoDB 专用配置文档。当前没有宣称实现应用层字段加密：部署必须限制 MongoDB 网络与账号权限、启用适当传输/磁盘保护，并避免数据库 dump 和日志泄露。凭据不会写入 TaskEvent、SDP 日志或配置命令输出，但授权前端能够收到 credential 是 TURN 使用的必然结果。

短期 TURN credential、独立加密密钥和轮换属于后续 secrets 数据化阶段。此前设计中“不持久化静态 TURN secret”的目标，由本期明确的静态配置需求作局部调整；JWT、HTTP header、SDP/ICE 临时凭据仍不得进入业务事件日志。

## 6. 实测方式

`e2e/run.sh` 会启动 MongoDB 和本地 coturn，并执行普通回环 WebRTC 及 TURN relay-only 测试。

```bash
./e2e/run.sh
```

macOS 默认尝试使用 `en0` 的局域网地址作为 coturn external IP；也可显式指定：

```bash
TURN_EXTERNAL_IP=192.168.1.4 ./e2e/run.sh
```

TURN 测试不是仅检查 JSON：hub 和 UA 都从 MongoDB 配置取得 TURN，双方设置 `ICETransportPolicyRelay`，DataChannel 建立后检查 selected candidate pair 必须为 relay-to-relay。测试容器使用固定 external/internal 地址映射，避免 coturn 在 Docker NAT 下产生不可达 relay candidate。

普通 WebRTC 用例仍严格限制 loopback；TURN 用例只允许 loopback 加指定测试 IP，不使用公网 STUN/TURN。浏览器、公网 NAT、TURNS、TURN over TCP/TLS 和多 hub 热更新仍待后续验收。
