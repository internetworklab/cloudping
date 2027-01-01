# CloudPing CLI 授权与统一身份映射设计

> 状态：已实现，已通过真实 MongoDB、Hub、Agent、CLI 和 Chrome 端到端验收，并通过 Kimi K3.1 Pro 两轮独立审查。
> 日期：2027-01-02。

## 1. 背景与目标

CloudPing 的 Task CLI 原先只从 `CLOUDPING_JWT_TOKEN` 取得 Hub Bearer Token。它适合自动化，但不适合交互终端用户，也无法在不给用户分发长期秘密的情况下复用 Web SSO。现有 Web SSO 已支持 GitHub、Google、Entra ID、Generic OIDC（可对应不同部署的 IdP）和 Visitor，provider 配置存于 MongoDB 并可热更新。

本次目标：

1. 保留静态 Token，新增 Authorization Code Flow with PKCE 和 Device Authorization Grant。
2. Hub 自己实现授权请求、授权决策、设备授权和 Token 端点；第三方 IdP 只完成 Web 身份认证，不作为 CLI Token 的穿透式转发目标。
3. Web 提供 CLI 授权确认和设备代码页面，登录后回到原授权请求。
4. 用独立 MongoDB 实体保存可复用的 IdP claims 字段映射，provider 可选引用；未配置时使用类型默认映射。
5. 保留并明确 `(provider instance, external subject)` 的身份命名空间，避免不同 IdP 的相同外部 ID 冲突。

非目标：动态 client 注册、任意 redirect URI、第三方 IdP Token 转发、隐式授权、自动判断 headless 环境、PKCE 失败后自动降级 Device Flow。首版不签发 refresh token；交互 Token 到期后重新执行用户选择的授权方式。

## 2. 三种 CLI 凭据取得方式

| 方式 | 启用条件 | 适用场景 | 凭据来源 | 是否网页登录 |
| --- | --- | --- | --- | --- |
| 静态 Token | `CLOUDPING_JWT_TOKEN` 非空，或 `--token-from-env` 指向的变量非空 | CI、脚本、既有自动化 | 已有 Hub JWT | 否 |
| PKCE | Token 为空且 `--auth-flow=pkce`；这是默认值 | 有浏览器的终端用户 | CLI 完成 loopback 授权码交换后得到 Hub JWT | 是 |
| Device | Token 为空且用户显式 `--auth-flow=device` | SSH、容器、无 GUI 的机器 | CLI 轮询设备授权后得到 Hub JWT | 在另一台设备的浏览器完成 |

关键规则：

- 静态 Token 优先；其非空时不得启动 listener、浏览器或设备轮询。
- `--auth-flow` 只接受 `pkce`、`device`，默认 `pkce`。不探测本地/headless 环境，不自动回退。
- `CLOUDPING_ORIGIN_DOMAIN`（也可用 `--origin-domain`）表示授权站点根，默认 `https://ping2.sh`；本地调试可用 `http://localhost:<port>`。
- `CLOUDPING_HUB_URL` 仍是 Task API 地址，保持原有默认和 `/api` 兼容。交互授权与 Task API 必须指向同一 Hub 部署；本地联调应同时设置两个变量。
- 可用环境变量 `CLOUDPING_AUTH_FLOW` 提供与 `--auth-flow` 相同的值。

示例：

```bash
# 默认 PKCE
globalping cli ping example.com

# 显式 Device Flow
globalping cli --auth-flow=device ping example.com

# 本地联调
export CLOUDPING_ORIGIN_DOMAIN=http://localhost:8082
export CLOUDPING_HUB_URL=http://localhost:8082
unset CLOUDPING_JWT_TOKEN
globalping cli --auth-flow=pkce ping example.com
```

### 2.1 本地凭据缓存

静态 Token 不进入缓存。交互 Token 按规范化 origin 隔离，保存到 `os.UserConfigDir()/cloudping` 下；目录权限 `0700`，文件权限 `0600`，原子替换，格式带版本。缓存包含 access token、到期时间和 flow，不包含 IdP 的 access token、client secret 或 device code。到期预留 30 秒裕量；失效后按用户指定 flow 重新授权。首版没有 refresh token，不伪造离线续期语义。

## 3. Authorization Code Flow with PKCE

### 3.1 CLI 时序

1. CLI 用 `crypto/rand` 生成至少 256 bit 的 `state` 和合法的高熵 `code_verifier`。
2. 计算 `code_challenge = BASE64URL-NOPADDING(SHA256(code_verifier))`，只支持 `S256`。
3. 在 `127.0.0.1:0` 启动临时 HTTP listener，得到实际端口；redirect URI 为 `http://127.0.0.1:<port>/callback`。
4. 打开 `${CLOUDPING_ORIGIN_DOMAIN}/api/oauth/authorize?...`，参数包括 `response_type=code`、固定 client、scope、redirect URI、state 和 PKCE challenge。
5. 浏览器完成 SSO 与授权确认。Hub 的一次性授权码经 loopback redirect 返回 CLI。
6. CLI 校验回调路径和 `state`，再向 `/api/oauth/token` 提交授权码、完全一致的 redirect URI、client ID 和原始 verifier。
7. Hub 原子消费授权码并校验 S256，签发 Hub JWT；CLI 缓存 access token 后用于 Task API。

浏览器打开失败只影响“自动打开”这个便利动作：CLI 显示 URL 并继续等待，不改变 flow，也不据此推断 headless。

### 3.2 redirect 与客户端约束

- 固定 public client ID：`cloudping-cli`；没有 client secret。
- 固定 scope：`cloudping`。
- 该 scope 不是 OIDC `openid` 请求；CLI 取得的是 Hub 自己签发的 API access JWT，不要求也不返回 OIDC `id_token`。Hub→第三方 SSO 的 OIDC 事务与 CLI→Hub 的 OAuth 事务完全分离。
- 仅允许 HTTP loopback IP literal `127.0.0.1` 或 `::1`，要求有效端口、精确 `/callback` 路径，不允许 query、fragment、userinfo。
- 不接受 `localhost` 作为 redirect 主机，避免不同解析结果；调试 origin 则可以使用用户明确给出的 `http://localhost`。
- 授权请求、授权码、state、PKCE challenge 必须绑定；Token 交换再次核对 client、redirect URI 和 verifier。
- 授权码只存 SHA-256，短寿命且原子单次消费。重复使用不能再次签发 Token。

## 4. Device Authorization Grant

1. CLI 向 `/api/oauth/device_authorization` 发送表单 `client_id=cloudping-cli&scope=cloudping`。
2. Hub 返回高熵 `device_code`、可人工输入的 `user_code`、`verification_uri`、`verification_uri_complete`、`expires_in` 和 `interval`。
3. CLI 显示 user code 和验证 URL；可以打开 complete URL，但打开失败不影响流程。
4. 用户在该页登录并确认授权。设备页不取得 device code，不签发或显示 access token。
5. CLI 以指定 interval 轮询 `/api/oauth/token`，grant type 为 `urn:ietf:params:oauth:grant-type:device_code`。
6. Hub 按标准返回 `authorization_pending`、`slow_down`、`access_denied`、`expired_token`；成功后原子消费设备授权并返回 Hub JWT。
7. `slow_down` 后增加后续轮询间隔；CLI 尊重 context 和设备有效期，不高速重试。

设备码和 user code 在数据库中均只保存 hash。user code 使用易读大写形式，比较前规范化；授权决策使用原子状态迁移，防止两个浏览器或重复请求同时批准。

## 5. Hub 自有端点契约

所有动态路由继续位于 `/api` 下。React 静态页面位于 `/login/authorize` 和 `/login/device`，它们不是新的 API 根。

| 方法与路径 | 是否需要 Web 会话 | 作用 |
| --- | --- | --- |
| `GET /api/oauth/authorize`（OAuth 查询参数） | 初始不需要 | 校验并创建授权请求，303 到 `/login/authorize?request_id=...` |
| `GET /api/oauth/authorize?request_id=...` | 可选 | 返回 `login_required`、`approval_required`、`completed` 或 `expired` |
| `POST /api/oauth/authorize/decision` | 需要 | 批准/拒绝，返回携带一次性 code 或 `access_denied` 的 loopback redirect URI |
| `POST /api/oauth/device_authorization` | 不需要 | 创建设备授权并返回设备/用户代码 |
| `GET /api/oauth/device?user_code=...` | 可选 | 返回设备授权页面状态 |
| `POST /api/oauth/device/decision` | 需要 | 批准/拒绝设备授权 |
| `POST /api/oauth/token` | public client | 授权码交换或设备轮询，返回 Hub JWT |

授权页面 API 只暴露 request ID、client、scope 和必要状态，不暴露第三方 IdP 配置、device code、授权码或已登录用户的敏感 claims。授权决策要求有效 Hub Web session、JSON 请求和同源检查。

Token 成功响应：

```json
{
  "access_token": "<hub-jwt>",
  "token_type": "Bearer",
  "expires_in": 3600,
  "scope": "cloudping"
}
```

实际 `expires_in` 由 Hub 配置决定。所有 token 响应（包括错误）使用 `Cache-Control: no-store`，成功响应还包括 `Pragma: no-cache`。错误使用 OAuth 标准 `error` 字段和可选 `error_description`，不返回内部 Mongo/JWT 秘密。

## 6. Web 页面与 SSO 回跳

### `/login/authorize`

- 无 session：加载动态 provider，显示登录选择。
- 有 session：显示 client/scope，允许 Allow 或 Deny。
- Hub 返回 redirect URI 后，前端再次验证 loopback IP、端口和 `/callback`，再导航，允许 Deny 也返回 CLI。
- 处理无效请求、加载失败、过期、已完成和重复提交。

### `/login/device`

- 支持从 `user_code` query 预填，也支持手工输入。
- 登录和授权确认沿用同一 URL，因此 SSO 后不丢失 user code。
- 批准或拒绝后提示返回终端；不做 Token 轮询。

provider start URL 附加 `return_to`。Hub 只接受有界的同源绝对路径，拒绝外部 scheme、host、network-path 和反斜杠，并以短期 HttpOnly、SameSite=Lax cookie 保存；SSO/visitor 成功回调优先回到该页面并清除 cookie。禁止开放重定向，也不能把 OAuth code 发给第三方 IdP。

## 7. MongoDB 授权数据模型

具体 Go 字段以实现为准，逻辑实体如下：

### `oauth_authorization_requests`

`_id` 为随机 request ID；保存 client、scope、redirect URI、state、PKCE challenge/method、状态、过期时间。批准时保存 Web session 的身份快照和授权码 hash。request 与 code 均有 TTL 索引。

### `oauth_device_authorizations`

保存 device code hash、规范化 user code hash、client、scope、状态、轮询时间/interval、过期时间和批准身份快照。device code 与 user code 均有唯一索引，TTL 清理由 MongoDB 执行；过期判断仍以应用时间为准，不能依赖 TTL 删除的及时性。

### 状态与并发

设备状态为 `pending -> approved|denied|expired`，`approved -> consumed|expired`；`denied`、`consumed`、`expired` 都是终态。授权请求和设备状态使用 Mongo 原子条件更新。只有 pending 能批准；只有 approved、未过期且未消费能换 Token；code/device 重用、过期和状态不符均失败。随机值使用 `crypto/rand`，至少 128 bit request ID、256 bit authorization/device secret。

## 8. 统一身份字段映射

### 8.1 独立实体

新增 `sso_claim_mappings` collection。每个映射有稳定 ID、时间戳及以下的 claims JSON Pointer 配置。每个输出字段是有序 pointer 数组，按顺序取第一个非空标量值，从而保留 `sub -> id`、`oid -> sub` 等兼容回退：

| 字段 | 必需 | 含义 |
| --- | --- | --- |
| `user_id` | 是 | IdP 内稳定用户唯一标识 |
| `username` | 否 | 展示用户名；为空时按默认回退 |
| `email` | 否 | 邮箱 |
| `organization` | 否 | 组织显示名 |
| `organization_id` | 否 | 组织稳定唯一标识 |

`sso_providers` 新增可选 `claim_mapping_id`。空值使用 provider 类型默认映射，引用不存在或内容非法时整个候选快照校验失败，保留最后有效注册表。`globalping sso import` 在原有 `providers` 外接受可选 `field_mappings`，旧 JSON 无需修改。Visitor 禁止引用映射。

映射实体和 provider 使用一致快照加载，二者变化都触发热更新。字段映射只负责 claims 解释，不把邮箱或组织名当作用户唯一标识。

### 8.2 默认映射

| Provider 类型 | 用户唯一标识 | 用户名回退 | 邮箱 | 组织字段 |
| --- | --- | --- | --- | --- |
| GitHub | `id`（稳定十进制） | `login` | `email`（若响应提供） | 显示名默认 `company`，不默认推断组织唯一 ID |
| Google | `sub`（兼容旧 userinfo 的 `id`） | `email`、`name` | `email` | 可读取 `organization`、`organization_id`；不把 hosted domain 当不可变 ID |
| Entra ID | 已验证 Token 的 `oid`，其次既有稳定 `sub` | `email`、`preferred_username` | `email` | 显示名默认 `organization`，组织唯一 ID 默认 `tid` |
| Generic OIDC | `sub` | `preferred_username`、`email`、`name` | `email` | 可读取 `organization`、`organization_id`，也可自定义 |
| Visitor | Hub 随机 visitor UUID，不经过 IdP mapping | visitor 名称 | 空 | 空 |

Generic OIDC 的 ID Token 与 UserInfo 合并时，UserInfo `sub` 必须与已验证 ID Token `sub` 一致；不一致应拒绝，而不是只记录日志。

### 8.3 跨 IdP 身份隔离与兼容

外部 subject 只有在 provider instance 命名空间中才有意义。现有实现分别使用 `github:<id>`、`google:<sub>`、`entraid-<provider>:<id>`、`oidc-<provider>:<sub>`，多实例 GitHub/Google 还包含 type/provider ID 前缀。provider ID 是 Hub 对 IdP instance 的稳定管理命名空间，但它不能单独取代 OIDC `(iss, sub)`：同一 provider ID 从 issuer A 改为 B 后，相同 sub 若沿用旧 subject 会静默继承旧 owner。

因此新增持久化的 `sso_identity_namespaces` 绑定，以 provider ID 为键保存 provider type 和不可变身份来源。首次导入/加载为既有 provider 绑定当前来源；之后 Generic OIDC issuer、Entra tenant/authority、GitHub/Google 身份 UserInfo 来源的变化，以及删除后用同 ID 重建为另一个 IdP，都会使导入或候选快照失败并保留 last-good。`--replace` 不删除这些绑定。需要更换 IdP 时必须使用新 provider ID；不能只靠文档提示管理员“这是迁移”。

普通旧 subject 保持原样，避免旧 JWT、黑名单、Task owner 和 Agent owner 无谓失效。但默认 Google 简写存在一个已确认边界：默认实例的原始 `sub=foo:123` 与额外实例 `foo` 的 `sub=123` 都会生成 `google:foo:123`。因此，默认 Google 的 sub 含冒号时使用 `sso2:google:<base64url(raw-sub)>` 的版本化无歧义格式；普通 Google sub 和其他 provider 格式不变。新增回归测试覆盖该碰撞。

另在内部 JWT 增加可选 `idp_id`、`external_subject`、`email`、`organization`、`organization_id`，使授权审计和后续组织策略不再依赖展示用户名。新增测试证明不同 provider instance 的相同外部 ID 产生不同内部 subject。修改 subject 映射、provider ID 或 IdP issuer 可能改变后续登录的 owner；已有 JWT 在到期前仍保留旧 subject，必须同时考虑 Task、幂等键、临时 Agent 和 subject 黑名单的迁移，不能静默宣称兼容。

为支持任意自定义 claims，GitHub/Google/OIDC/Entra 必须保留经过各自身份验证链取得的原始 JSON claims，而不是只把固定 DTO 的少数字段交给 mapper。数字 ID 使用 `json.Number` 等无损表示，禁止经 `float64` 舍入。组织名称、组织 ID 都只是可选属性，不参与 owner 计算；GitHub `company` 不等于经确认的组织成员关系，Google `hd` 也只是 hosted domain。

## 9. 安全与运维要求

- 所有秘密只在必要位置使用，不写日志、设计文档、session note 或测试输出。
- Web 会话沿用 Hub JWT 验证、visitor/reject 和 blacklist 策略；CLI Token 也使用同一验证链。
- 授权码和设备授权不能通过 URL 写入请求日志；现有日志只记录 path，不记录 query。
- 授权决策有同源检查，Cookie 使用 HttpOnly、Secure、SameSite=Lax；本地 HTTP 调试按浏览器 loopback 规则验收。
- 全局 IP rate limit、请求体/URL 长度限制、短 TTL 和唯一索引共同限制暴力请求。
- 不信任 `Host` 或 `X-Forwarded-*` 生成 verification URI；Hub 显式配置外部 origin。
- 不改变系统 CA 规则；`--insecure` 仍只用于本地测试。

## 10. 验收计划

1. 单元/契约：三种凭据优先级、默认 pkce、显式 device、S256、state、loopback、code 单次使用、device 全状态与 slow_down、缓存权限、跨 IdP 隔离、默认/自定义映射。
2. Mongo：授权/设备 TTL 与唯一索引、原子批准与消费、字段映射事务导入、provider+mapping 热更新、非法快照恢复。
3. Web：MiniMax M4 实现的页面测试、TypeScript、lint、静态导出。
4. 真实联调：本地 Mongo replica set、Hub、模拟 OIDC IdP、生产 Agent；Chrome 分别完成 PKCE 和 Device 登录/批准/拒绝/过期路径。
5. CLI：无环境 Token 时通过两种 flow 完成 Task；验证静态 Token 不触发网页、缓存复用、显式 device 不启动 loopback listener。
6. 独立审查：使用 `kimi-coding/k3.1-pro` 检查协议、安全、并发、兼容和测试真实性；发现问题修复并复验。

## 11. 权威来源

以下是一手规范，而非第三方博客：

- [RFC 6749 — The OAuth 2.0 Authorization Framework](https://www.rfc-editor.org/rfc/rfc6749)：授权码、Token 端点、错误和 access token 基本语义。
- [RFC 6750 — OAuth 2.0 Bearer Token Usage](https://www.rfc-editor.org/rfc/rfc6750)：Bearer Token 的 HTTP 使用与 `no-store` 等要求。
- [RFC 7636 — Proof Key for Code Exchange](https://www.rfc-editor.org/rfc/rfc7636)：verifier/challenge、S256 和授权码交换绑定。
- [RFC 8252 — OAuth 2.0 for Native Apps](https://www.rfc-editor.org/rfc/rfc8252)：public native client、loopback redirect 和外部浏览器最佳实践。
- [RFC 8628 — OAuth 2.0 Device Authorization Grant](https://www.rfc-editor.org/rfc/rfc8628)：设备授权响应、轮询、标准错误和设备码安全。
- [RFC 9700 — OAuth 2.0 Security Best Current Practice](https://www.rfc-editor.org/rfc/rfc9700)：授权码单次使用、精确 redirect 校验、PKCE 与 CSRF 防护。
- [RFC 7519 — JSON Web Token](https://www.rfc-editor.org/rfc/rfc7519)：`iss`、`sub`、`aud`、`exp`、`jti` 等 Hub JWT 字段。
- [OpenID Connect Core 1.0](https://openid.net/specs/openid-connect-core-1_0.html)：ID Token、UserInfo、标准 claims；`sub` 应与 issuer 共同理解，UserInfo 的 `sub` 必须与 ID Token 一致。
- [RFC 6901 — JavaScript Object Notation Pointer](https://www.rfc-editor.org/rfc/rfc6901)：自定义字段映射使用的 JSON Pointer 语法，避免点号路径与 claim 名称冲突。
- [MongoDB TTL Indexes](https://www.mongodb.com/docs/manual/core/index-ttl/)：过期文档清理语义；TTL 删除不是实时的，因此应用仍需显式检查 expires_at。

## 12. 实施结果与限制

### 已交付

- Hub 新增 `pkg/oauth`，持久化授权请求、一次性授权码和设备授权；实现本文全部 `/api/oauth/*` 端点、标准错误、PKCE S256、设备轮询和 JWT 签发。已验证的错误也会经 loopback 返回；默认端口被规范化。
- CLI 实现 `--auth-flow=pkce|device`、默认 PKCE、`--origin-domain` / `CLOUDPING_ORIGIN_DOMAIN`、`--auth-timeout` 和静态 Token 短路。交互凭据按 origin 与 flow 隔离缓存，目录 `0700`、文件 `0600`，旧格式无 flow 的缓存会重新授权。TaskBatchRunner、TUI、Bot、Email 等非交互调用显式禁用浏览器/设备授权。
- MiniMax M4 完成 `/login/authorize` 与 `/login/device`：动态 SSO、授权/拒绝、user code 输入与核对、失效/加载状态、loopback 安全校验和异步防重复提交。
- `sso_claim_mappings` 与 provider `claim_mapping_id` 已实现，`field_mappings` 导入、类型默认映射、热更新、原始 claims 和无损数字 ID 均已落地。`sso_identity_namespaces` 防止 provider ID 更换 IdP 后错绑 owner，且覆盖旧库尚未首次 List 的导入顺序。
- 普通旧 subject 保持兼容；默认 Google 含冒号的 sub 使用 `sso2` 编码。相同 external subject 在不同 provider 中产生不同内部 subject。

### 验证结果

- `go test ./...`、`go vet ./...`、`git diff --check` 通过。CLI、OAuth、SSO、SSO Web、Handler 在真实 Mongo replica set 下的 race 测试通过。OAuth 并发批准/兑换、设备状态、旧库 namespace 导入回滚均有真实 Mongo 集成覆盖。
- Web 21 个测试文件、448 个测试通过；`next build` 成功，`/login/authorize` 和 `/login/device` 均为 Static。lint 0 error，只有 4 条其他文件的既有 warning。恢复 `web/out/.gitkeep` 后，使用不含忽略产物的文件树执行 `go test ./web` 通过。
- Chrome 完成自定义 mapping 的 Acme Device 批准、默认 mapping 的 Other Realm PKCE 批准和 Device 拒绝；审查修复后再次完成两种成功路径。三个页面均无控制台错误，视觉布局正常。
- 真实生产 Agent 通过 QUIC 注册。Device 和 PKCE 获得的 JWT 分别完成 `example.com` DNS 查询，均返回 `NOERROR` 与实际 answers；静态 Token 也完成同一路径且不触发浏览器。macOS 非 root raw-socket Ping 返回执行错误，未把它算作成功，最终以真实 DNS 数据面验收。
- JWT 实测：Acme 与 Other Realm 的 `external_subject` 都是 `shared-subject`，内部 subject 分别为 `oidc-acme:shared-subject` 和 `oidc-other-realm:shared-subject`；邮箱、组织名、组织 ID、issuer、audience 正确，缓存权限为 `0600`。
- Kimi K3.1 Pro 第一轮发现 7 项问题：干净构建占位、旧库首次 namespace 绑定窗口、授权错误未回 loopback、默认端口同源、Device 异步竞态、缓存 flow 缺失、JSON Pointer 数组下标。全部修复并补测试后，第二轮确认全部关闭，未发现新的确证问题。

### 剩余边界

- 首版不签发 refresh token；access token 到期后按所选 flow 重新授权。没有实现动态 client 注册、第三方 IdP Token 穿透或第三方 SSO 自身 PKCE 改造。
- 端到端使用本地模拟 OIDC IdP，没有调用真实公共 GitHub、Google 或 Entra 服务；既有各 provider 测试保持通过，但生产 IdP 配置仍需部署方验收。
- 验证使用本地 HTTP 和临时开发证书，不代表公网反向代理、生产 PKI 或多 Hub 部署已经验收。`CLOUDPING_ORIGIN_DOMAIN` 与 `CLOUDPING_HUB_URL` 在部署时必须指向同一 Hub。
- 修改 user_id 映射会改变后续登录的 owner；更换 IdP 必须使用新 provider ID。组织属性当前不参与 owner 或组织授权，不能仅凭 company/hosted domain 做组织授权。
