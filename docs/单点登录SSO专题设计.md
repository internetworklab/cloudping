# 单点登录（SSO）专题设计

> 状态：动态 provider 已实现并通过 Mongo、OAuth/OIDC 流程及 Firefox 验收
> 日期：2027-01-01

## 1. 架构

SSO provider 的唯一数据源是 MongoDB。导入 CLI 写入配置，Hub 通过 change stream 热更新，静态 Next.js 登录页通过公开 API 获取入口；不再使用 SSO 相关 `NEXT_PUBLIC_*_LOGIN_URL` 或 Hub 静态 OAuth flags。

```text
globalping sso import → MongoDB → change stream → Hub 原子快照
                                               ├─ /api/login/providers
                                               └─ /api/login/as/<id>/start|auth
Browser 静态 /login → TanStack Query 定时/聚焦刷新 → 动态按钮
```

更新时先完整解密、校验并构造所有 handler，再一次替换快照。非法更新保留最后有效快照；合法导入可以修复数据库中的非法旧文档。禁用或删除只影响后续登录，不撤销已有 Hub JWT。

核心实现：[pkg/sso](../pkg/sso)、[pkg/ssoweb](../pkg/ssoweb)、[pkg/cli/sso.go](../pkg/cli/sso.go)、[pkg/cli/hub_web.go](../pkg/cli/hub_web.go)。

## 2. 数据模型

集合 `sso_providers` 保存以下公共字段；`sso_provider_manifest` 保存单调递增的 revision，与整文件导入处于同一事务。

| 字段 | 含义 |
| --- | --- |
| `_id` / JSON `id` | 唯一实例标识，用于路由和身份命名空间，最长 64 位小写字母、数字、`_`、`-` |
| `type` | 实现大类：`github`、`google`、`entra_id`、`generic_oidc`、`visitor` |
| `display_name` | 用户可见名称，1～80 字符，与 ID 无关 |
      | `sort_order` | 展示序号，0～1000000 的整数，缺省为 0；按升序展示，重复时按 `id` 字典序升序 |
| `enabled` | 是否出现在公开列表并允许后续登录 |
| `icon_data_url` | 实际存入数据库的 data URL 图标；空输入按 type 填默认值 |
| `claim_mapping_id` | 可选的 claims 映射实体 ID；空值使用该 provider 类型的内置默认映射，visitor 不允许配置 |
| `config` | 类型化配置，公开 API 不返回 |
| `created_at` / `updated_at` | 导入时维护的时间戳 |

导入时禁止同一 ID 改 type；需要换类型时应使用新 ID。一个快照最多一个 visitor。

集合 `sso_claim_mappings` 保存可复用的字段映射。`user_id`、`username`、`email`、`organization`、`organization_id` 都是有序 JSON Pointer 数组，按顺序取第一个非空标量；`user_id` 至少一项。原始 claims 使用无损 JSON 数字解码，唯一标识缺失时拒绝登录，其余属性可以为空。provider 与 mapping 作为同一 revision 的快照加载，两者变化都会触发热更新；公开 provider API 不暴露 mapping 内容。

类型化 `config`：

| type | 字段 |
| --- | --- |
| `github` / `google` | `client_id`、`client_secret`、`redirect_url`、`scopes`；可选 `authorize_url`、`token_url`、`userinfo_url`、`revocation_url`，用于企业部署或 mock |
| `entra_id` | `tenant_id`、`client_id`、`client_secret`、`redirect_url`、`scopes`；可选 `authority_url` |
| `generic_oidc` | 任意 OIDC `issuer_url`、`client_id`、`client_secret`、`redirect_url`、`scopes`；discovery/JWKS/userinfo 由 issuer 发现 |
| `visitor` | 空对象 |

所有外部 endpoint 默认要求 HTTPS。`allow_insecure_http=true` 仅允许 localhost/127.0.0.1，供本地验收使用。iEdon、Kioubit 只是两个 `generic_oidc` 示例，不再拥有特殊装配逻辑；任意其他 issuer 使用同一类型即可接入。

client secret 使用独立 32 字节密钥进行 AES-256-GCM 加密，密文带 `enc:v1` 版本，AAD 绑定 provider ID/type/字段。Hub 和导入 CLI 通过 `--sso-provider-config-key-from-env` 或 `--sso-provider-config-key-from-file` 使用同一密钥；不要复用 JWT 密钥。

图标仅允许 base64 的 SVG、PNG、JPEG、WebP，最大 128 KiB。SVG 会拒绝脚本、事件属性、`foreignObject` 和外部资源。

## 3. 公开 API

`GET /api/login/providers` 无需登录，返回 `Cache-Control: no-store`，只包含 UI 必需字段：

```json
{
  "providers": [
    {
      "id": "acme",
      "type": "generic_oidc",
      "display_name": "Acme OIDC",
            "sort_order": 10,
      "icon_data_url": "data:image/svg+xml;base64,...",
      "start_url": "/api/login/as/acme/start"
    }
  ]
}
```

无可用 provider 时返回 `{"providers":[]}`。visitor 的 `start_url` 为 `/api/login/as/visitor`，其他类型为 `/api/login/as/<id>/start`。公开响应不包含 `config` 或 client secret。API 和前端均按 `sort_order` 升序排列，重复序号按 `id` 字典序升序，`display_name` 不参与决胜；旧记录缺少该字段时按 0 处理。

登录回调统一为 `https://<公开域名>/api/login/as/<id>/auth`。dispatcher 只接受精确路径和 GET，不再使用旧 handler 的宽泛后缀匹配。

## 4. 导入与热更新

完整示例见 [docker/sso-providers.example.json](../docker/sso-providers.example.json)，包含当前全部类型。外部示例默认 disabled，补齐配置后启用；visitor 默认启用。

```shell
globalping sso import \
  --file=docker/sso-providers.example.json \
  --mongodb-database=cloudping \
  --sso-provider-config-key-from-file=/secure/path/sso-config-key
```

- 导入 envelope 除 `providers` 外可包含 `field_mappings`，旧文件保持有效。多个 provider 可以引用同一个 mapping，悬空引用和 visitor 引用会被拒绝。
- `--replace` 在同一事务中替换文件描述的 provider 与 mapping 集合；省略时只 upsert。旧文件没有 mapping 时，其 provider 使用默认映射。
- JSON 字符串支持 `${ENV_NAME}` 占位符。CLI 在解析后安全展开并编码，secret 不必写入 JSON。
- 导入成功后会递增 revision，运行中的 Hub 自动重载，无需重启。
- 导入使用独立 Mongo client；Hub 复用 Task 的 client，并在 disconnect 前停止 watcher。

部署 profiles 通过一次性 `sso-import` 服务导入 `sso-providers.json`，Hub 初始为空也能随后热上线。

## 5. 前端行为

[web/app/login/page.tsx](../web/app/login/page.tsx) 继续复用原 Card/BrandMark 静态布局，只把 provider 数据改为 [web/apis/sso-providers.ts](../web/apis/sso-providers.ts) 动态获取：

- 首次加载显示进度提示；初始失败显示错误与 Retry；空数组显示明确空状态。
- 每 15 秒及窗口聚焦时刷新，后台刷新保留上一份成功列表。
- 按钮以 `id` 为 key，普通文案为 `Continue with <display_name>`，visitor 使用独立文案。
- 图标直接渲染 data URL，失败时回退通用图标。
- 不重新构建前端即可看到 provider 新增、改名、禁用和删除。

## 6. 身份兼容

| 默认 provider | Hub subject |
| --- | --- |
| GitHub `github` | `github:<numeric-id>` |
| Google `google` | `google:<sub-or-id>` |
| Generic OIDC `<id>` | `oidc-<id>:<sub>` |
| Entra `entra` | `entraid-entra:<oid-or-sub>` |
| visitor | `visitor:<uuid>` |

普通默认 ID 的既有 subject 保持不变。额外的 GitHub/Google 实例使用 `github:<id>:<numeric-id>`、`google:<id>:<sub>`。默认 Google 的原始 sub 含冒号时可能与额外实例碰撞，因此该特殊情况使用 `sso2:google:<base64url(raw-sub)>`；普通默认 subject 不变。Task owner 继续由 subject 派生，因此 provider ID 不应随展示名变化，修改 subject 映射或 IdP issuer 也必须按 owner 迁移处理。

Hub JWT 另含可选 `idp_id`、`external_subject`、`email`、`organization`、`organization_id`。组织属性不参与 owner；GitHub company、Google hosted domain 等不能未经验证就当作组织授权依据。Generic OIDC 的 UserInfo sub 与 ID Token sub 不一致时拒绝登录。详细 CLI 授权和映射契约见 [CLI 授权与统一身份映射设计](CLI授权与身份映射设计.md)。

集合 `sso_identity_namespaces` 持久保存 provider ID 到 type/身份来源的不可变绑定，防止同一 provider ID 更换 issuer 或删除重建后把另一个 IdP 的相同 sub 错绑到旧 owner。首次加载绑定当前来源；之后身份来源变化、类型变化或删除后用同 ID 接入另一个 IdP 都会被拒绝，`--replace` 不删除绑定。更换 IdP 必须使用新 provider ID。

## 7. 验证结果

- `pkg/sso`：模型、加密、图标、JSON、真实 Mongo 导入/revision/watch、非法旧配置修复、race、vet。
- `pkg/ssoweb`：动态 API、热增删改、类型变更拒绝、GitHub/Google/两个任意 OIDC 的完整回调、错误 state/code/nonce，以及 Entra TLS mock 流程。
- Web：159 个测试、lint、静态构建通过。
- Firefox：两个任意 OIDC、GitHub、Google、visitor 均完成真实登录；热新增 Fourth Realm 可直接登录；热改名/删除、空列表、503 错误和 Retry 均已验证。
- 数据层：全类型示例导入成功，secret 为密文，非法直接更新保留旧快照，合法导入可恢复。

- 追加字段映射与 namespace：真实 Mongo 覆盖默认/自定义 mapping、热更新、旧库无 List 导入、replace 删除重建、事务回滚和 race；同一外部 sub 在不同 provider 中产生不同 owner。
- CLI OAuth：Chrome 完成 PKCE、Device 与拒绝路径，真实 Agent DNS 返回 NOERROR；Web 更新为 448 个测试，静态构建通过。详见 [CLI 授权与统一身份映射设计](CLI授权与身份映射设计.md)。

Entra 验收使用 MSAL 当前实现和 mock 流程，不替代其线上 ID Token 密码学校验。第三方 SSO 自身的 PKCE、服务端会话撤销和 basic profile 的 `subject_id` 语义问题仍未改造；CLI→Hub 的 PKCE 与 Device Flow 已实现，不应与上游 SSO 事务混淆。
