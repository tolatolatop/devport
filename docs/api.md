# REST API

控制面使用 `/api` 前缀，JSON 请求使用 `Content-Type: application/json`，错误返回 `{"error":"说明"}`。时间戳为 Unix 秒。单个 JSON 请求体上限为 256 KiB，未知字段会被拒绝。控制台使用 HttpOnly 会话 Cookie，写请求需要匹配的 Origin。CLI 和自动化使用 `Authorization: Bearer <token>`。`X-Organization` 选择组织，默认 `default`。

完整的 [七步 API 用例](api-flow.md) 演示从启动临时服务、邀请注册到发送消息、停止工作区和回收资源的流程。

## 例子

使用 CLI 可以避免在 shell 历史里记录登录密码。含凭据的 JSON 用 `devport api 方法 路径 -` 从标准输入读取，请勿在命令行写入敏感数据。

```sh
export PATH="$PWD/bin:$PATH"
devport login admin
devport api GET /api/organization
devport api POST /api/workspaces '{"name":"lab","template":"alpine","ttl_minutes":90}'
devport api GET /api/workspaces
devport api GET '/api/audit?actor=admin&limit=20'
```

自动化调用可以使用组织内服务账号的限时令牌。使用 Python 标准库从已注入的环境读取令牌。

```python
import json
import os
import urllib.request

req = urllib.request.Request(
    os.environ.get("DP_URL", "http://127.0.0.1:3170") + "/api/workspaces",
    headers={
        "Authorization": "Bearer " + os.environ["DP_TOKEN"],
        "X-Organization": os.environ.get("DP_ORG", "default"),
    },
)
with urllib.request.urlopen(req, timeout=10) as response:
    for workspace in json.load(response):
        print(workspace["name"], workspace["status"])
```

## 会话、账号和组织

| 方法和路径 | 请求或结果 |
| --- | --- |
| `GET /api/public` | 站点名称、公告、是否配置 OIDC 和是否带有会话 Cookie |
| `POST /api/invitations` | 站点管理员提交 `email`，返回 `invite` 和 `expires`。绑定当前组织和邮箱，15 分钟内单次使用。重复签发会撤销旧邀请，管理员负责安全交付 |
| `POST /api/register` | 受邀人提交 `invite`、`name`、`email`、`password`，非浏览器请求附加 `X-DevPlatform: 1`。成功返回 201 和 `user`、`org`。仅支持新建开发者，密码 12–72 字节，之后单独登录 |
| `POST /api/login` | `login`、`password`、可选布尔 `cli`。非浏览器登录附加 `X-DevPlatform: 1`。`cli=true` 时返回一次明文令牌 |
| `GET /api/me`、`POST /api/logout` | 当前账号及组织，或撤销当前会话 |
| `GET /api/sessions`、`POST /api/sessions` | 列出会话或用 `label`、`days` 创建个人令牌。有效期 1–90 天 |
| `DELETE /api/sessions/{id}` | 使用会话列表返回的 ID 撤销自己的令牌 |
| `POST /api/password` | `current`、`password`。更改成功会撤销其他会话 |
| `GET /api/users`、`POST /api/users` | 站点管理员列出或创建用户。创建需要 `name`、`email`、`password`，支持 `role` 和 `admin` |
| `PATCH /api/users/{name}` | `disabled`、`admin`、`revoke`。提交会撤销该账号的会话，不能修改本人 |
| `POST /api/service-accounts` | 站点管理员提交 `name`、`role`、`days`，返回服务令牌 |
| `POST /api/service-accounts/{name}/rotate` | 提交 `days`，新令牌仅展示一次 |
| `POST /api/organizations` | `name` 为组织标识，`title` 为显示名 |
| `GET /api/dashboard` | 返回 `context`（同组织接口）、`workspaces`（可见工作区列表）、`unread`（当前组织是否有未读通知） |
| `GET /api/notifications` | 本人在当前组织的工作区通知，按 ID 降序，每页 50 条。可选 `before` 获取更早的一页 |
| `POST /api/notifications/read` | 提交 `{"through":123}`，使用当前页最新通知的 ID 标记该条和之前的通知已读，返回更新条数 |
| `GET /api/organization` | 当前组织、模板、角色、权限列表、区域和有效个人配额 |
| `PUT /api/members/{name}` | `{"role":"developer","groups":["team"],"budget":4}` |
| `PUT /api/groups/{name}` | `{"role":"auditor","bonus":2}` |
| `PUT /api/roles/{name}` | 权限字符串数组，例如 `["workspace.create","audit.read"]` |
| `DELETE /api/members/{name}`、`/api/groups/{name}`、`/api/roles/{name}` | 移出成员或删除未引用的角色和组 |
| `PUT /api/policy` | 完整替换当前组织策略，先读取 `GET /api/organization` 中的 `org.policy` 再修改 |
| `PUT /api/site` | `brand` 和 `banner`，仅站点管理员可用 |

目录预配使用独立的 [SCIM 用户与组接口](enterprise.md#scim-目录同步)。

## 计算节点

以下管理接口只在 `master` 模式注册，需要站点管理员权限。涉及节点或 SSH 凭据时，公开地址须为 HTTPS 或本机回环 HTTP。节点名以小写字母开头，后续允许小写字母、数字和连字符，总长 1–40，保留 `local` 和 `auto`。操作示例见[部署指南](cluster.md)。

| 方法和路径 | 请求与结果 |
| --- | --- |
| `GET /api/slaves` | 全站节点数组，含当前在线状态、资源与工作区数量 |
| `GET /api/slaves/watch` | WebSocket。建立后立即发送同格式 JSON 数组，之后每 5 秒复查会话和权限并推送快照。浏览器可用 `?org=组织名` 选择组织 |
| `POST /api/slaves` | `{"name":"east-vm"}` 手动登记，201 返回包含 `master`、`instance`、`name` 和 `token` 的私有配置，只显示一次 |
| `POST /api/slaves/{name}/rotate` | `{"confirm":"east-vm"}` 立即撤销手动节点原凭据，断开原连接，返回新配置，保留工作区绑定 |
| `POST /api/slaves/{name}/deploy` | 首次传 SSH 目标和凭据。重新部署时只需凭据，只允许原目标及指纹。200 返回 `name`、`online:true` 和 `resources`。SSH 成功后等待 15 秒仍未收到新连接的报告时，202 返回 `online:false`，可继续查询状态 |
| `PATCH /api/slaves/{name}` | `{"draining":true}` 暂停新分配，传 `false` 恢复 |
| `POST /api/slaves/{name}/uninstall` | SSH 凭据加 `confirm` 节点名，卸载已托管的服务并撤销登记 |
| `DELETE /api/slaves/{name}` | `{"confirm":"east-vm"}` 仅撤销登记和连接，不访问 VM |

SSH 目标字段为 `host`、`port`（默认 22）、`user`、`host_key_sha256`（例如 `SHA256:…`）。认证使用 `password` 或 `private_key`，加密私钥同时提供 `passphrase`。不接收用户提供的安装命令。指纹、SSH、预检或远端服务操作失败返回 502。若 SSH 执行中断且结果未知，保留登记与待验证的节点凭据，可查询状态或向原目标重试。目标冲突、并发变更同一节点或仍有工作区绑定时移除节点返回 409。并发节点变更达到 8 项返回 429。

节点列表含 `name`、`created`、`draining`、`busy`、`online`、`last_seen`、`workspaces`、`reserved_cpu`、`reserved_memory_mb`、`resources` 和可选的 `ssh` 目标。`resources` 提供 `hostname`、`arch`、`cpu`、`load_1m`、`memory_mb`、`available_mb`、`disk_mb`、`disk_free_mb`、`uptime_seconds` 和 `docker`。离线时上一次报告仅供参考，master 重启会清空内存中的报告，等待重新上报。

仅供 slave 的接口使用独立的 `Authorization: Bearer <节点令牌>` 和 `X-DevPort-Instance: <部署标识>`。`GET /api/slaves/{name}/verify` 成功返回 204。`GET /api/slaves/{name}/connect` 使用 `devport.slave.v1` WebSocket 子协议，预检带 `X-DevPort-Probe: 1`，不替换在线连接。该令牌不能登录用户接口，用户会话也不能冒充节点。

## 模板与工作区

单机内置模板区域为 `local`。master 模式下，`GET /api/organization` 的 `mode` 为 `master`，`regions` 返回 `auto` 和已登记节点名。模板的 `region` 可选择 `auto` 或固定节点，已发布的模板不允许变更区域。

标识最多 40 个字符，以小写字母开头，其余可使用小写字母、数字和连字符。创建或更新模板用 `PUT /api/templates/{name}`。首次发布 `version` 为 0，后续提交当前版本号，版本不匹配返回 409。可用 `GET /api/templates/{name}/versions` 读取最近 100 个版本。工作区创建绑定具体模板版本，选择更新时复用已有卷。

```json
{
  "name": "preview",
  "version": 0,
  "kind": "web",
  "description": "静态预览",
  "image": "runzhliu/deepseek-harness:0.2.1-rc.2-r1",
  "command": "mkdir -p /workspace/public && exec python3 -m http.server 8080 --bind 127.0.0.1 --directory /workspace/public",
  "port": 8080,
  "cpu": 1,
  "memory_mb": 256,
  "cost": 1,
  "network": false,
  "groups": [],
  "region": "local",
  "prebuilds": 0,
  "max_minutes": 240,
  "idle_minutes": 30,
  "stop_schedule": "0 20 * * 1-5",
  "weekdays_only": true,
  "no_autostart": false,
  "require_latest": false,
  "disabled": false
}
```

| 方法和路径 | 行为 |
| --- | --- |
| `GET /api/workspaces` | 当前用户在本组织中可见的工作区 |
| `POST /api/workspaces` | 传入 `name`、`template`、可选 `ttl_minutes` 和 `schedule`。master 的自动模板可传 `slave` 指定节点，否则自动分配。响应的 `slave` 为实际绑定节点，没有可用容量时返回 503 |
| `GET /api/workspaces/{id}` | 状态、当前版本、最近活动、共享和权限 |
| `PATCH /api/workspaces/{id}` | 可单独提交 `schedule`、`ttl_minutes`、`favorite` 或完整的 `shares` 映射，如 `{"shares":{"alice":"connect","bob":"view"}}` |
| `POST /api/workspaces/{id}/start`、`/stop`、`/update` | 异步启动、停止、升级后启动。升级需要先停止 |
| `POST /api/workspaces/{id}/delete` | `{"confirm":"工作区名称"}`，永久删除数据卷 |
| `POST /api/workspaces/batch` | `{"action":"stop","ids":["ID1","ID2"]}`。最多 100 项，支持 `start`、`stop`、`update` |
| `PUT /api/workspaces/{id}/model` | 向运行中的私人 DSH 工作区提交 `model` 和 `api_key`，新建 Harness 会话。使用 HTTPS 或本机回环地址 |
| `GET /api/workspaces/{id}/model` | 返回 `configured`，已配置时还返回 `model`、`session_id` 和 `expires`。始终隐藏密钥 |
| `DELETE /api/workspaces/{id}/model` | 提前清除当前实例的工作区模型配置，保留 Harness 历史 |
| `POST /api/workspaces/{id}/messages` | 提交 `{"message":"你好"}`。成功时返回 `status`、`role`、`message`、`model`、`session_id`、`request_id`。未启动、未配置、配置已过期或正在处理其他消息返回 409 |
| `POST /api/workspaces/{id}/touch` | 更新活动时间 |
| `GET /api/workspaces/{id}/history` | 最近 50 条工作区事件 |
| `POST /api/workspaces/{id}/exec` | `{"command":"pwd"}`。返回 `stdout`、`stderr`、`code` 和 `truncated`。每个输出流上限 1 MiB，最长等待 120 秒，断开后进程可能继续执行 |
| `GET /api/workspaces/{id}/terminal`、`/ssh` | WebSocket 升级。浏览器终端传输二进制数据帧和 JSON 窗口尺寸文本帧。SSH 使用 CLI 的 `ssh-stdio` |
| `POST /api/workspaces/{id}/grant` | 默认应用传 `{}`，也可传 `port`。仅将 30 秒单次票据通过浏览器表单 POST 到返回的独立应用 URL，禁止在日志或查询字符串记录票据 |

模型接口仅适用于 `kind=dsh` 且 `model_api=true` 的模板。当前发布版本与工作区使用的版本都需启用此项。仅所有者可操作，登录会话和 API 实例须保持一致，配置在 120 秒内有效。支持的模型、隐私边界和限额见 [模型与数据边界](api-flow.md#模型与数据边界)。

创建及状态操作的成功响应表示任务已提交。轮询工作区状态直至 `running`、`stopped`、`dormant` 或 `error`。删除成功后详情返回 404。状态冲突、重名和配额不足返回 409。失败时先查看 `error` 和工作区历史。CLI 已封装轮询。

## 监控

`GET /healthz` 检查控制面数据库。`GET /metrics` 返回 Prometheus 文本。`GET /api/status` 向站点管理员返回数据库类型、区域状态和节点心跳。`database` 字段取值为 `sqlite`、`postgres` 或 `mysql`。保留的 `postgres` 布尔字段仅在使用 PostgreSQL 时为 `true`。响应不含连接串。`mode` 标明运行模式。master 的 `regions` 给出每个 slave 的在线与 Docker 综合状态。`/metrics` 增加按 `name` 区分的 `devport_slave_up`、`devport_slave_docker_up` 和 `devport_slave_last_seen_seconds`（最后报告的 Unix 秒）。

`GET /api/insights` 汇总模板运行时长、启动次数、配额和预构建库存。`GET /api/audit` 支持 `actor`、`action`、`target` 精确匹配，`limit` 最多 1,000 条，下一页传入上页最后一条的 `id` 作为 `before`。
