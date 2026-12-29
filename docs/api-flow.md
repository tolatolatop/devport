# 七步 API 用例

[主用例](../internal/app/api_flow_test.go)按顺序发出 HTTP 请求并检查状态码、工作区所有者、Harness 会话 ID 和模型回复。[辅助代码](../internal/app/api_flow_fixture_test.go)负责启动服务、轮询状态和清理资源。无需提前创建账号或启动 DevPort。

## 运行

在仓库根目录执行。先按 [构建说明](../README.md#在本机运行)准备 Go、Make、C 编译器和 Docker。用例使用本机 `/var/run/docker.sock` 和已有的 DSH 镜像。

```sh
docker image inspect runzhliu/deepseek-harness:0.2.1-rc.2-r1 >/dev/null
make api-test
```

如果镜像尚未安装，可先执行 `docker pull runzhliu/deepseek-harness:0.2.1-rc.2-r1`，也可以导入离线镜像。

| 命令 | 执行范围 |
| --- | --- |
| `make api-test` | 在测试进程启动真实 HTTP 服务，使用 SQLite、Docker 和 DeepSeek Harness。仅替换最后一段到模型厂商的 HTTP 请求，检查目标、鉴权和消息内容。无需模型密钥。 |
| `DP_TEST_MASTER=1 make api-test` | 通过 HTTP 手动注册测试节点，在同一测试进程启动使用真实 WebSocket 和 Docker 的 slave，验证工作区绑定和上述全部步骤。 |
| `make api-live` | 编译并启动独立的 `bin/devport serve`，调用 [DeepSeek Chat API](https://api-docs.deepseek.com/)。正常路径只发一次计费请求，实际费用由提供方决定。 |

真实验证时在终端运行 `make api-live`，按提示输入临时密钥，输入不回显。也可以通过标准输入或 CI 密钥变量 `DEEPSEEK_API_KEY` 注入。请勿在命令参数、源码或日志中填写密钥。普通 `make test` 和 `make check` 会跳过此用例。

## 请求顺序

用例每次都使用随机回环端口、临时目录、新数据库和随机密码。写操作发送 `Content-Type: application/json` 和 `X-DevPlatform: 1`。登录后使用 `Authorization: Bearer <token>`。默认组织是 `default`，其他组织需要在认证请求上发送 `X-Organization`。

| 步骤 | 方法和路径 | 请求与断言 |
| --- | --- | --- |
| 1 启动 | `GET /healthz` | 轮询到 200。管理员随后准备模板和邀请，退出自己的会话。 |
| 2 注册 | `POST /api/register` | `{"invite":"<一次性邀请>","name":"flow","email":"flow@example.test","password":"<随机密码>"}` → 201。新账号仅获邀请组织的 `developer` 角色。 |
| 3 登录 | `POST /api/login` | `{"login":"flow","password":"<同一密码>","cli":true}` → 200。保存响应中的 `token`，验证成员权限。 |
| 4 启动空间 | `POST /api/workspaces` | `{"name":"api-flow","template":"dsh-chat"}` → 200。创建会自动启动，保存 `id`，轮询 `GET /api/workspaces/{id}` 到 `running`。 |
| 5 配置模型 | `PUT /api/workspaces/{id}/model` | `{"model":"deepseek-flash","api_key":"<临时密钥>"}` → 200。检查 `configured`、`session_id` 和 `expires`。用 `GET` 读回同一会话。 |
| 6 发送消息 | `POST /api/workspaces/{id}/messages` | `{"message":"只回复指定的随机校验串……"}` → 200。核对 `status=completed`、`role=assistant`、模型、会话、请求 ID 和本次生成的随机校验串。 |
| 7 停止空间 | `POST /api/workspaces/{id}/stop` | 200。轮询状态到 `stopped`，再次发送消息必须返回 409。 |

管理员准备工作也通过 HTTP 完成。管理员登录后向 `POST /api/invitations` 提交 `{"email":"flow@example.test"}`，保存返回的 `invite`。再从 `GET /api/organization` 读取 `org.templates["dsh-test"]`，将副本的 `name` 改为 `dsh-chat`，设置 `version=0`、`model_api=true` 和 `network=false`，通过 `PUT /api/templates/dsh-chat` 发布。管理员退出后，注册由受邀人完成，余下所有操作使用普通开发者的会话。

已有的已停止工作区可直接调用 `POST /api/workspaces/{id}/start` 后轮询。日常停止会保留卷。测试结束时用例会额外调用 `POST /api/workspaces/{id}/delete`，提交 `{"confirm":"api-flow"}`，确认详情返回 404，退出登录并关闭临时服务。失败时也会尝试同样的清理。

## 模型与数据边界

- 只有显式启用 `model_api` 的 DSH 模板支持此接口。默认模板保持关闭。工作区必须在运行中且没有共享对象。仅所有者可用，遵守组织的浏览器限制、终端限制和模板访问策略。
- 使用 HTTPS 或本机回环地址配置密钥。`PUT` 选择 Harness 模型并创建新会话，密钥有效性在发送消息时验证。可选 `deepseek-flash` 和 `deepseek-v4-pro`。用例使用前者。
- 配置在当前 API 进程内存保留最多 120 秒，绑定登录会话和本次工作区构建。多副本部署时将配置和消息请求路由到同一实例。`DELETE /api/workspaces/{id}/model` 可提前清除配置。退出登录、停止重启或配置过期后需要重新设置。
- 容器保持 `network=none`。Harness 通过容器内回环端口和单次 Docker exec 通道接收答复。控制面只向固定的 DeepSeek HTTPS 端点发送本次文本和至多五轮既往 API 对话，不转发工作区文件、环境快照或工具声明。此接口用于文本问答，不能代替通用的编程代理或为其他应用提供联网出口。
- 每条消息最多 8192 字节，回答上限为 512 个输出 token。单次操作最长 90 秒且受密钥到期时间约束，同时只允许一个模型操作。收到回复后还需核对 Harness 中对应请求的完成事件与文本。若上游已响应而回写失败，重试可能产生额外费用。
- API 响应、控制面审计与数据库不保存模型密钥。审计记录操作、模型名或请求 ID，消息和回复由 Harness 写入工作区卷。请勿把密钥放进聊天内容，使用完成后及时在提供方撤销临时密钥。

## 验证记录

2026-12-24 使用 `make api-live` 和 `deepseek-flash` 完成一次真实验证。Harness 记录的助手文本为 `DEVPORT_OK_CAB30BF2`，与当次随机校验串一致。停止后的请求返回 409，临时工作区与卷已删除。每次执行都会重新生成校验串。
