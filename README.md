# DevPort

DevPort 支持单机运行和一个 master 管理多台虚拟机上的 slave。开发者通过中文控制台、CLI 或 REST API 创建环境，进入浏览器终端、SSH 或 DeepSeek Harness。团队管理员可以设置组织、角色、配额、调度和审计。

![DevPort 中文工作区控制台](docs/images/workspaces.png)

DevPort 是参考 Coder 工作区使用方式独立编写的项目。默认使用 SQLite，内嵌前端、容器转发程序和供 SSH 下发的 Linux slave。本项目与 Coder 官方无关，使用自己的 API、模板、数据库和访问协议。功能覆盖和差异见 [企业功能说明](docs/enterprise.md)。

## 在本机运行

需要 Linux 或 WSL2、Go 1.26 及以上、C 编译器、Make、gzip 和一个可访问的 Linux Docker Engine。构建使用 CGO 编译 SQLite。首次构建需要下载 Go 模块或预置模块缓存。默认运行时无需 Node.js、Terraform、外部数据库或公共 CDN。

```sh
git clone https://github.com/tolatolatop/devport.git
cd devport
make build
./bin/devport serve
```

1. 访问 [http://127.0.0.1:3170](http://127.0.0.1:3170)。请按原样使用主机名和端口。
2. 首次启动会创建 `admin`。在本机另开终端，用 `cat data/admin_password` 读取初始密码。也可以在首次启动前通过 `DP_ADMIN_PASSWORD` 提供 12–72 字节的密码。已有数据库不会重置密码。
3. 登录后在「个人设置」更改密码，妥善保管或清理初始密码文件。新建工作区时选择本机已有镜像的模板。
4. 点击「终端」进入容器。使用 DSH 模板时点击「打开应用」，平台在服务端完成 DSH 原生登录，浏览器地址不包含 DSH 启动令牌。

**请用 `make build` 编译。** 构建会生成 `bin/devport` 和 `bin/devport-slave`。若 master 使用私有 CA，可用 `make build SLAVE_CA=/path/to/ca.pem` 将公开证书打入 slave，详见[部署指南](docs/cluster.md#为-slave-内嵌信任证书)。直接从干净源码执行 `go build .` 会缺少转发程序和 SSH 部署资源。

| 内置模板 | 本地镜像 | 默认资源 | 持久化 |
| --- | --- | --- | --- |
| `alpine` | `alpine:latest` | 1 核、512 MB | `/workspace` |
| `dsh-test` | `runzhliu/deepseek-harness:0.2.1-rc.2-r1` | 2 核、4096 MB | `/workspace` 和 `/home/node/.dsh` |

平台不会自动拉取镜像。可先用 `docker image inspect alpine:latest` 确认，或用 `docker load -i image.tar` 从离线包导入。可联网的机器也可以手动运行 `docker pull alpine:latest`。镜像由各自发布方提供。生产模板建议锁定镜像摘要。

默认网络为 `none`，容器内的服务通过 Docker exec 通道访问。需要让容器直接访问外部模型、代码仓库或包源时，请先确认网络策略，再在模板里显式开启桥接网络并升级工作区。

## 选择部署模式

默认 `standalone` 在一台主机上管理工作区，兼容 `-mode all`。要通过控制台的子域名访问 DSH，请先[配置工作区应用子域名](docs/operations.md#工作区应用子域名)。需要多台 VM 时，在独立的数据目录启动 master。将下方的 `<控制台域名>` 替换为实际主机名。

```sh
DP_URL='https://<控制台域名>' DP_APP_HOST='<控制台域名>' \
  ./bin/devport serve -mode master -data ./master-data
```

站点管理员进入「计算节点 → SSH 部署」，填写 VM 地址、主机指纹和密码或私钥。master 提供 HTTP 与 WebSocket 服务，无需访问 Docker 套接字。每台 slave 主动回连，只管理本机资源和 Docker。创建工作区时可自动选择节点，或用 `devport create demo alpine --slave east-vm` 指定已登记的节点。

已用 32 个独立 slave 进程和同一 Docker 守护进程验证了 32 个工作区同时运行与 master 重启恢复。SSH 安装要求目标 VM 具备同架构 Linux、systemd、Docker、root 或免密 sudo。支持界面卸载和虚拟机本地卸载。参见[部署、重连与卸载指南](docs/cluster.md)和[验收范围](docs/validation.md#计算节点验收)。

## 选择数据库

同一个程序支持三种数据库，通过 `DP_DATABASE_URL` 选择。留空时继续使用 `DP_DATA/platform.db`，已有 PostgreSQL 连接串也可直接使用。

| 数据库 | `DP_DATABASE_URL` 示例 |
| --- | --- |
| SQLite | 留空，或 `sqlite:///srv/devport/platform.db` |
| PostgreSQL | `postgres://devport:password@pg.example.com:5432/devport?sslmode=verify-full` |
| MySQL 5.7 | `mysql://devport:password@mysql.example.com:3306/devport?tls=true` |

外部数据库需先建库，程序启动时自动建表。连接串指向另一个库时不会自动迁移数据。配置、权限和多节点部署见[部署与维护](docs/operations.md#数据库配置)。

## 用 API 跑通一次对话

运行 `make api-test` 即可依次启动临时服务、注册受邀用户、登录、启动 DSH 工作区、配置模型、发送消息并停止工作区。需要本机已有内置模板 `dsh-test` 使用的镜像。用例通过真实 HTTP 接口操作，只有最后一段到模型厂商的请求使用测试替身，结束时自动删除临时工作区和卷。

要通过 DeepSeek 验证真实回复，请单独运行 `make api-live` 并按提示输入临时密钥。该命令会产生模型调用费用。DSH 模板须显式启用消息 API，测试会自动完成此设置。容器仍使用 `none` 网络，控制面仅在所有者授权后向 DeepSeek 提交对话文本。详见 [七步请求和断言](docs/api-flow.md) 与 [Go 用例](internal/app/api_flow_test.go)。

## 命令行

```sh
./bin/devport login admin
./bin/devport create sandbox alpine
./bin/devport list
./bin/devport exec sandbox 'pwd && id'
./bin/devport shell sandbox
./bin/devport stop sandbox
./bin/devport start sandbox
./bin/devport show sandbox
```

`stop` 删除计算容器并保留命名卷。`start` 根据模板重建容器，卷以外的文件会丢失。`delete` 还会永久删除该工作区的卷，需要提供 `--confirm 工作区名`。退出控制面会保留已启动的工作区，策略调度需要运行中的构建进程。

连接 OpenSSH 可以使用下列命令。先将 `bin` 加入 `PATH`，并完成 DevPort CLI 登录。

```sh
export PATH="$PWD/bin:$PATH"
ssh -o 'ProxyCommand=devport ssh-stdio %h' sandbox
```

可用 `DP_URL`、`DP_ORG`、`DP_TOKEN` 或 `DP_CLI_CONFIG` 切换站点、组织和登录凭据。`devport --help` 列出可用命令。CLI 默认将会话保存至用户配置目录下的 `devport/session.json`。

## 适用范围

- 个人和小团队可在一台 Docker 主机上离线使用 SQLite 版本。
- 团队可以使用 PostgreSQL 或 MySQL 5.7，分开部署 API、构建进程与应用代理，使用 OIDC、SCIM 用户与组同步、服务账号、多组织角色、组权限、审计和资源配额。
- 模板支持命令行、DSH、自定义 Web 服务、版本发布、预构建和强制更新。浏览器应用按工作区和端口分配独立域名。
- 直接操作 Docker 的单机进程或 slave 需要 Docker 管理权限。请只在可信管理主机运行，为不互信的租户安排独立 Docker 节点和隔离边界。请勿直接暴露默认 HTTP 配置。

## 源码目录

- `main.go` 是 DevPort 入口，负责分派服务端和 CLI 命令。
- `internal/app/` 包含服务启动、HTTP API、工作区管理、身份认证、CLI 和对应测试。
- `internal/database/` 管理数据库适配和表结构，`internal/engine/` 管理容器。
- `internal/slave/` 和 `internal/deploy/` 分别负责计算节点运行和 SSH 部署。
- `cmd/relay/` 和 `cmd/slave/` 是容器转发程序和独立计算节点程序的入口。
- `web/` 存放前端资源。新增资源类型或子目录时，请同步检查 `web/embed.go` 的嵌入规则。
- `scripts/` 存放集成测试和基准脚本，`docs/` 存放使用与运维文档。

## 测试与性能

```sh
make test
make check
make api-test
make integration
make cluster-test
make postgres-test
make mysql-test
make benchmark
```

外部数据库测试分别使用本地镜像 `postgres:17-alpine` 和 `mysql:5.7`。浏览器和分离进程验收见 [验证与基准](docs/validation.md)。本机在空工作区、登录后单连接查询的三轮测试中，使用 PostgreSQL 的 DevPort 请求中位延迟约 1.40 ms，默认 SQLite 约 0.35 ms。平台负载、接口内容和宿主环境都会影响结果。

## 文档

- [单机与 master + slave 模式](docs/cluster.md)
- [部署、配置和备份](docs/operations.md)
- [企业功能、角色与边界](docs/enterprise.md)
- [REST API 与示例](docs/api.md)
- [验证与基准](docs/validation.md)
- [登录页](docs/images/login.png) · [手机视图](docs/images/mobile.png) · [工作区通知](docs/images/inbox.png)
- [第三方组件与许可](THIRD_PARTY.md)
