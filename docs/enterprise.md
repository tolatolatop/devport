# 企业功能与范围

本项目以 [Coder 的公开功能分类](https://coder.com/pricing) 和本地 Docker 开发工作区的操作流程为参考，独立实现了以下能力。没有引入 Coder 服务端或企业授权代码。DevPort 无法直接读取 Coder 的数据库、Terraform 模板、许可证或客户端会话。

## 覆盖范围

| 能力 | DevPort 实现 | 边界 |
| --- | --- | --- |
| 身份 | 邀请注册、用户名或邮箱登录、OIDC、组织与组及角色同步、SCIM 用户与组子集、个人令牌和服务账号 | 一个登录 IdP，多组声明映射。SCIM 组绑定默认组织。未实现 SAML 或独立 MFA |
| 组织治理 | 多组织、内置及自定义角色、组、组附加配额、模板组限制、工作区共享、成员数上限 | 站点管理员可切换所有组织，角色权限按并集合并 |
| 运维与成本 | 组织及个人配额、模板成本、CPU 和内存限制、并发预留、预构建池、批量操作、使用时长和 Prometheus | 成本为配置的整数单位，无云账单采集。批量原子性适用于任务提交，Docker 构建可分别失败 |
| 调度 | 五段式 cron、空闲停止、最长运行时间、强制定时停止、模板工作日限制、组织静默时段、休眠和可选删除 | 按组织时区，约 15 秒检查一次。自动删除默认关闭 |
| 访问 | 独立应用域名、HTTP 与 WebSocket、浏览器终端、SSH ProxyCommand、端口限制、仅浏览器策略 | 仅支持容器回环目标。SSH 主机通过平台身份验证，SFTP 需要镜像内提供服务端程序 |
| 站内通知 | 构建就绪、失败、停止、休眠、删除和定时启动配额不足，分页查阅及标记已读 | 仅工作区所有者可在对应组织查阅，按工作区构建和事件类型去重，保留 30 天。未配置外部消息渠道 |
| 审计 | 账号、组织、模板、工作区构建、应用访问、终端及 SSH 连接事件，审计查询和 JSON 导出 | 显式执行的命令正文需开启记录。交互式 PTY 默认只记连接起止，无按键录制、DSH 提示词拦截或完整会话录像 |
| 外部集成 | 多个 Git OAuth2 服务、PKCE、加密的外部令牌、授权后克隆到个人工作区 | 需管理员配置和可信的可联网镜像。只提供按需 HTTPS 克隆 |
| 部署 | [单机与 master + slave](cluster.md)、SSH 部署及卸载、SQLite、PostgreSQL、MySQL 5.7、多副本调度、独立构建进程和代理、多个 mTLS Docker 区域、品牌名与公告 | slave 模式使用单个活动 master。不内置数据库集群、全球中继网络、Terraform、Kubernetes 编排或任意外部工作区 Agent |
| AI 开发 | DeepSeek Harness Web 免手填启动令牌、持久化项目和配置、可选的 [DeepSeek 文本消息接口](api-flow.md)，可通过模板运行其他 Web 工具 | 未实现 Coder Agents、AI Bridge、模型计费、提示词审计或原厂商业支持 |

## 权限模型

| 内置角色 | 组织内能力 |
| --- | --- |
| `admin` | 所有权限、用户组和自定义角色管理 |
| `developer` | 创建工作区，管理和连接本人拥有的工作区 |
| `operator` | 创建、运维管理和使用分析，不能仅凭运维角色进入他人工作区 |
| `auditor` | 查阅审计和使用分析 |

自定义角色可组合 `workspace.create`、`workspace.manage`、`workspace.connect`、`template.manage`、`member.manage`、`policy.manage`、`audit.read`、`insights.read`。角色和所在组授予的权限取并集。管理员可以将接口令牌权限限制到具有专用角色的服务账号。服务令牌最长 90 天，轮换会撤销该账号的全部已有令牌。用户个人 API 令牌继承本人权限。

组织成员可被授予 `view` 或 `connect`。后者允许操作工作区内的文件、终端和应用。管理他人资源与连接他人资源是两项独立权限，同时持有这两项可修改共享设置。组织策略可以关闭共享、自选端口、SSH 或平台终端。仅浏览器策略限制连接渠道，API 仍可管理工作区。已打开的终端、SSH 和应用 WebSocket 约每 10 秒复查权限。

## 配额和调度

- 组织总预算覆盖普通工作区与预构建池。个人配额采用成员覆盖值或组织默认值，再叠加组额外配额。0 表示不限额。启动中、运行中、停止中、删除中和异常状态保守计入占用。异常工作区需要成功停止或删除后释放配额。
- 定时启动例 `0 9 * * 1-5` 表示工作日早上 9 点。静默时段按组织时区阻止定时启动和补充预构建池，手动启动仍然可用。静默开始和结束相同表示禁用，支持跨午夜。
- 个人 TTL、组织和模板最长运行时间共同限制单次运行时长。组织与模板都配置空闲时限时使用较短的非零时限。保持连接的 WebSocket、终端和 SSH 会刷新活动时间。模板还可设置强制停止 cron、禁用自动启动或仅工作日自动启动。
- 设置 `dormant_days` 后，持续停止的工作区会进入休眠。`delete_days` 以休眠开始时间为起点。**启用自动删除会永久移除满足规则的工作区和命名卷，包括已有工作区。**
- 预构建池只包含未分配工作区。分配在数据库事务中完成，已交付的工作区不会重新放回池中。根据组织配额和静默时间补充库存。强制更新会阻止连接旧模板的工作区，用户停止并再次启动后应用新版本。

## OIDC 与 SCIM

向 IdP 注册回调地址 `${DP_URL}/auth/callback`，设置 `DP_OIDC_ISSUER`、`DP_OIDC_CLIENT_ID` 和 `DP_OIDC_CLIENT_SECRET`。默认范围为 `openid profile email`，可用 `DP_OIDC_SCOPES` 增加 IdP 所需范围。登录使用授权码、PKCE、state 和 nonce，验证 ID Token，要求已验证邮箱。身份按 issuer 与 subject 绑定，不按相同邮箱合并现有本地密码账号。

`DP_OIDC_SIGNUP=true` 允许合格的新身份自动建号。未开启时只允许已绑定用户和由 SCIM 预配的匹配邮箱。规则使用 ID Token 内的字符串或字符串数组声明。下面的组织、角色和用户组需要先存在。

```sh
export DP_OIDC_RULES='[
  {"claim":"groups","value":"engineering","org":"default","role":"developer","groups":["platform"]},
  {"claim":"groups","value":"reviewers","org":"research","role":"auditor","groups":[]}
]'
```

每个组织首个匹配规则决定直接角色，其他匹配规则只合并用户组。再次登录时取消已经不匹配的同步成员关系。没有规则时，自动注册的 OIDC 用户进入默认组织并取得开发者角色。同步在登录时进行，紧急停用请通过站点管理或 SCIM 触发。未匹配任何组织的用户可能处于已登录但未分配组织的状态。

### SCIM 目录同步

设置 `DP_SCIM_TOKEN` 后使用专用的 Bearer 令牌访问 `/scim/v2`。普通用户及站点管理员的站内令牌均无法调用。接口实现了 [SCIM 2.0 协议](https://www.rfc-editor.org/rfc/rfc7644.html) 和[核心资源定义](https://www.rfc-editor.org/rfc/rfc7643.html) 的常用子集。要求生产部署采用 HTTPS，连接器使用 `application/scim+json` 或 `application/json`。

| 资源 | 支持的操作 |
| --- | --- |
| `GET /scim/v2/ServiceProviderConfig` | 查询 PATCH、查找和分页支持 |
| `/scim/v2/Users` | GET 列表、POST 预配。按 `userName`、`id`、`externalId` 做单条件 `eq` 筛选 |
| `/scim/v2/Groups` | GET 列表、POST 创建。按 `displayName`、`id`、`externalId` 做单条件 `eq` 筛选 |
| 上述集合加 `/{id}` | GET 读取、PUT 替换、PATCH 局部修改和 DELETE。创建成功返回 Location 和稳定的资源 ID |

列表支持 `startIndex`（从 1 开始）和 `count`（默认 100，最多 1000），例如 `GET /scim/v2/Users?filter=userName%20eq%20%22alex%22`。每个 PATCH 最多 1000 条操作，整体请求上限 256 KiB。多条操作在同一个数据库事务里执行。暂不支持 Bulk、排序、ETag、嵌套组、密码写入或完整的 SCIM 过滤语法。

预配用户时需要 `userName` 和邮箱。若 `userName` 本身是有效邮箱，可以省略 `emails`。符合本地标识规则的用户名可直接作为资源 ID，其他格式会自动分配一个本地 ID。修改 `userName` 不改变已有工作区归属。SCIM 预配不会创建本地登录密码。用户通过已验证的 OIDC 邮箱首次绑定身份，后续使用相同签发者与 subject 登录。无 OIDC 规则时自动加入默认组织，配置规则时先通过登录同步或管理接口建立组织成员关系。

```json
{
  "userName": "alex",
  "externalId": "hr-124",
  "displayName": "Alex",
  "emails": [{"value": "alex@example.org", "primary": true}],
  "active": true
}
```

用户的 PATCH 支持替换 `userName`、`displayName`、`externalId`、`emails` 和布尔型 `active`。邮箱变更会撤销该用户的会话。DELETE 为软停用，与设置 `active=false` 一样撤销会话并停止其工作区，已有数据保留。重新激活不会恢复旧会话。目录令牌不能接管已有本地用户。

使用 `POST /scim/v2/Groups` 创建目录组，例如 `{"displayName":"工程组","members":[{"value":"alex"}]}`。成员值必须使用服务返回的用户 ID，且已是默认组织的 SCIM 成员。在控制台「成员与用户组」中为该组指定角色、额外配额，可将该组用于模板权限。只有目录接口能修改这类组的成员，目录本身不决定角色与配额。OIDC 声明请映射到本地组，避免多个来源修改同一组。用户移出默认组织后需要重新加入目录组。删除仍被模板引用的组会返回 409，应先调整模板权限。

下例向组资源提交 PATCH，展示添加及移除两种成员操作。

```json
{
  "schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
  "Operations": [
    {"op": "add", "path": "members", "value": [{"value": "sam"}]},
    {"op": "remove", "path": "members[value eq \"alex\"]"}
  ]
}
```

## Git OAuth

默认关闭。为每个 Git 服务注册回调 `${DP_URL}/auth/git/<id>`。将 JSON 配置写入私有文件，设置 `DP_GIT_PROVIDERS_FILE` 指向它。示例中的主机和凭据需要替换成自己的配置。

```json
[
  {
    "id": "internal",
    "host": "git.example.org",
    "username": "oauth2",
    "authorize_url": "https://git.example.org/oauth/authorize",
    "token_url": "https://git.example.org/oauth/token",
    "client_id": "APPLICATION_ID",
    "client_secret": "APPLICATION_SECRET",
    "scopes": ["read_repository"]
  }
]
```

`DP_SECRET_KEY_FILE` 指向一个包含 32 字节随机密钥的十六进制文本文件，可使用 `openssl rand -hex 32` 在受保护目录中生成。所有 API 节点使用相同密钥，备份与数据库分开。访问和刷新令牌使用 Go 标准库 AES-GCM 加密，并绑定用户名、提供方标识、Git 主机、客户端和令牌端点。更换密钥后需要重新授权。

用户在「个人设置」连接提供方，然后在未共享、允许联网、安装 Git 的个人工作区详情中选择「克隆仓库」。输入 `team/repo.git` 等相对路径。授权操作将令牌经标准输入交给容器内的 Git 进程，工作区内有足够权限的进程仍可能读取该令牌。只对可信镜像和可信工作区授权。断开操作删除本地记录，撤销上游授权请使用 Git 服务提供的撤销入口。
