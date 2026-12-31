# 部署与维护

## 架构

[master + slave 模式](cluster.md)由一个 master 提供 HTTP、WebSocket、调度和应用代理。每台 slave 主动回连 master，独立管理本机资源与 Docker。下图为默认单机和原有进程拆分模式的直接连接方式。

```text
浏览器 / CLI / OpenSSH
    │
    ├── 控制台、API、终端与 SSH 通道 ─── DevPort API ─┐
    └── 每个工作区端口独立域名 ─────────── DevPort Proxy ─┤
                                                        ├── SQLite / PostgreSQL / MySQL 5.7
                                    DevPort Worker ─────┘

API / Proxy / Worker ── Unix socket 或 mTLS ── Docker Engine
                                                      └── workspace
                                                           ├── /workspace
                                                           ├── /home/node/.dsh  (DSH)
                                                           └── /devport-relay → 127.0.0.1
```

默认一个进程承担全部角色。浏览器在独立域名兑换与会话、工作区和端口绑定的短期票据。Docker exec 传输复用多个流，容器内转发程序只连接本容器回环端口，无需公开容器端口。转发程序在每次创建容器时写入，主机及受管 Linux Docker 节点需要相同 CPU 架构。

## 环境变量与参数

| 变量 | 默认或示例 | 用途 |
| --- | --- | --- |
| `DP_LISTEN` | `127.0.0.1:3170` | 实际监听地址，亦可用 `-listen` |
| `DP_URL` | `http://127.0.0.1:3170` | 控制台对外 origin。非回环监听必须显式指定。请求 Host 必须匹配 |
| `DP_APP_HOST` | `localhost:3170` | 应用域名后缀，包含非标准端口，不含协议、路径和通配符 |
| `DP_DATA` | `data` | 私有数据目录。请保持目录权限 0700 |
| `DP_ADMIN_PASSWORD` | 留空自动生成 | 仅在首次初始化空库时使用 |
| `DP_DATABASE_URL` | 留空使用 SQLite | 选择 SQLite、PostgreSQL 或 MySQL 5.7，详见[数据库配置](#数据库配置) |
| `DP_MODE` | `standalone` | 也可通过 `-mode` 选择 `master`、`slave`、兼容别名 `all` 或 `api`、`worker`、`proxy` |
| `DP_SLAVE_CONFIG` | `/opt/devport-slave/config.json` | 仅用于 `devport serve -mode slave`，可用 `-slave-config` 覆盖。独立程序使用 `devport-slave -config` |
| `DP_NODE` | 角色加随机后缀 | 每个进程唯一的节点标识 |
| `DP_DOCKER_HOST` | `unix:///var/run/docker.sock` | 本地区域引擎，支持绝对 Unix 套接字路径或 `https://host:2376` |
| `DP_DOCKER_CERTS` | 无 | 远程 Docker 的 `ca.pem`、`cert.pem`、`key.pem` 所在目录 |
| `DP_REGIONS` | 无 | JSON 对象，按区域名指定其他 Docker 引擎。master 和 slave 均不使用这些远程引擎选项 |
| `DP_TLS_CERT`、`DP_TLS_KEY` | 无 | 同时设置可由 Go 直接终止 TLS |
| `DP_METRICS_TOKEN` | 无 | 监控专用令牌，至少 32 个字符。站点管理员也可访问 `/metrics` |
| `DP_SCIM_TOKEN` | 无 | 至少 32 个字符。未设置时不注册 SCIM 路由 |
| `DP_OIDC_*`、`DP_GIT_PROVIDERS_FILE`、`DP_SECRET_KEY_FILE` | 无 | 见[身份和外部集成](enterprise.md) |

`-workers` 默认 3，范围 1 至 64。`-session-hours` 默认 12，范围 1 至 720。请通过受保护的环境文件或密钥管理器提供秘密，避免将连接串和令牌写入命令历史、URL 或仓库。

## 数据库配置

服务启动时从 `DP_DATABASE_URL` 选择数据库。站点管理员可以在「站点设置」或 `GET /api/status` 的 `database` 字段确认当前类型。三种模式共用一个可执行文件。

| 类型 | 连接配置 | 初始化 |
| --- | --- | --- |
| SQLite | 留空或 `sqlite://`，也可指定 `sqlite:///srv/devport/platform.db` | 默认文件位于 `DP_DATA/platform.db`，新文件权限为 0600。自定义绝对路径时需提前创建父目录 |
| PostgreSQL | `postgresql://devport:password@pg.example.com:5432/devport?sslmode=verify-full` | 兼容 `postgres://` 和原有的 lib/pq 键值连接串。准备专用数据库或 schema |
| MySQL 5.7 | `mysql://devport:password@mysql.example.com:3306/devport?tls=true&timeout=5s` | 默认端口 3306，使用 InnoDB 和 `utf8mb4`。可用 `CREATE DATABASE devport CHARACTER SET utf8mb4 COLLATE utf8mb4_bin` 建库 |

示例中的 `password` 是占位符。URL 用户名和密码中的特殊字符需做百分号编码，例如 `@` 写成 `%40`、`/` 写成 `%2F`。远程连接请配置受信任的数据库证书。MySQL 的 `tls=true` 和 PostgreSQL 的 `sslmode=verify-full` 需要能验证服务器证书和主机名。

MySQL 连接可设置 `timeout`、`readTimeout`、`writeTimeout` 等驱动参数。程序统一使用 `utf8mb4_bin` 排序规则和 `clientFoundRows=true`，确保更新相同内容时也能识别已有记录。连接串不接受 `autocommit`、`foreign_key_checks` 等服务器变量。

外部数据库账号需要在目标库内建表、创建索引和外键以及读写数据的权限。程序启动时按需创建表，保留原有 SQLite 和 PostgreSQL 数据。MySQL 5.7 的建表操作会单独提交，若初始化中断，可修复问题后重新启动。首次使用空库时请提供 `DP_ADMIN_PASSWORD`，或确保私有目录中无旧的 `admin_password` 文件。

仅修改连接串不会搬移旧库的账号、工作区或部署标识。已有站点切换到另一种数据库前，需单独备份、迁移并验证数据，所有节点应一起切换。

## 单机和远程访问

- 单机直接执行 `make run`。本机浏览器需要支持 `*.localhost` 回环解析。通过 SSH 端口转发访问时，控制台和应用端口需一起可达。
- 远程访问可将[工作区应用部署在控制台的子域名下](#工作区应用子域名)。面向互不信任的用户时，建议为应用使用独立的注册域名，不要在应用域名下部署管理页面或共享父域 Cookie。
- 反向代理必须保留浏览器的 `Host` 与 `Origin`，转发 WebSocket Upgrade，请勿记录票据表单内容、认证头或 Cookie。控制面只记录直接连接地址，不信任任意来源的 `X-Forwarded-For`。代理部署时需要在入口实施按客户端的速率控制。
- 访问控制台地址的 `/healthz` 检查数据库连通性，站点管理员通过 `/api/status` 查看区域引擎和节点。健康接口不会代替工作区端到端探测。
- 一般 Web 模板需要镜像内存在 `/bin/sh`，指定在前台运行的命令和 HTTP 端口，容器里要能通过 `127.0.0.1` 访问该端口。应用须能处理代理改写后的回环 Host 与 Origin。

### 工作区应用子域名

DevPort 按工作区 ID 和端口自动生成应用地址。使用控制台域名作为应用后缀时，DSH 的地址为 `https://w<工作区ID>-3080.<控制台域名>`。无需为每个工作区单独添加 DNS 记录，也无需公开容器的 3080 端口。

以下步骤适用于 Nginx 与单机 DevPort 或 master 同机、由 Nginx 在 443 端口提供 HTTPS 的部署。将 `<控制台域名>` 替换为完整主机名，不含协议、端口或路径。

#### 1. 配置 DNS 和证书

| DNS 名称 | 解析目标 |
| --- | --- |
| `<控制台域名>` | Nginx 入口地址 |
| `*.<控制台域名>` | 同一入口地址 |

用 A 记录指向 IPv4 地址，使用 IPv6 时添加 AAAA 记录。申请一张同时覆盖上面两个名称的 TLS 证书。仅覆盖控制台域名的证书无法用于工作区子域名，通配符证书也不会自动覆盖控制台域名本身。

#### 2. 设置 DevPort 启动环境

在启动 DevPort 的终端中执行以下命令。若由服务管理器启动，请将相同的变量写入服务环境配置并重启服务。

```sh
export DP_LISTEN=127.0.0.1:3170
export DP_APP_HOST='<控制台域名>'
export DP_URL='https://<控制台域名>'
```

`DP_APP_HOST` 中不要填写 `*.`。首次单机部署在项目根目录执行 `make run`，集群部署按[启动 master](cluster.md#1-启动-master)操作。已有部署保留原来的模式和数据目录，检查启动参数中的 `-url`、`-app-host` 和 `-listen` 是否覆盖了环境变量。

#### 3. 配置 Nginx

将以下配置放在 Nginx 的 `http` 块内或该块引入的配置文件中，替换域名、证书链和私钥路径。保留原始 `Host` 和 `Origin`，让 DevPort 区分控制台与应用，并校验来自浏览器的请求。

```nginx
map $http_upgrade $devport_connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    server_name <控制台域名> *.<控制台域名>;

    ssl_certificate     <证书链绝对路径>;
    ssl_certificate_key <私钥绝对路径>;

    location / {
        proxy_pass http://127.0.0.1:3170;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
        proxy_set_header Origin $http_origin;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $devport_connection_upgrade;
        proxy_read_timeout 3600s;
        proxy_buffering off;
    }
}
```

使用 IPv6 时在 `server` 块内增加 `listen [::]:443 ssl;`。执行 `sudo nginx -t && sudo nginx -s reload` 检查配置并重新加载。

#### 4. 验证访问

在设置了上述环境变量的终端中检查控制台与通配子域名的解析结果，再请求控制台健康接口。

```sh
dig +short "$DP_APP_HOST"
dig +short "w$(openssl rand -hex 12)-3080.$DP_APP_HOST"
curl -fsS "$DP_URL/healthz"
```

两次查询都应解析到入口地址。健康检查成功后，登录控制台，启动 DSH 工作区并点击「打开应用」。确认浏览器跳转到该工作区的子域名并正常加载 DSH。直接访问未授权的应用地址会收到 401，请从控制台重新打开应用以获取访问票据。

## 多实例和构建节点

本节适用于直接连接 Docker 的进程拆分部署。使用 slave 的集群请按[单 master 方案](cluster.md)部署，slave 不连接数据库。

跨主机部署时，让所有副本连接同一个可写的 PostgreSQL 或 MySQL 5.7 数据库，使用一致的 `DP_DATABASE_URL`、`DP_URL`、`DP_APP_HOST`、区域映射及认证配置。每个进程使用不同的 `DP_NODE`。共享会话和构建状态由数据库保存。API 节点应通过密钥管理器挂载相同的 SSH 主机私钥 `DP_DATA/ssh_host_key`，避免 OpenSSH 在切换副本后报告主机密钥变化。

| 模式 | 行为 |
| --- | --- |
| `standalone` 或 `all` | 完整 HTTP 接口、应用代理、任务执行与调度。可部署多个副本 |
| `api` | 控制台、API、终端、SSH 和应用路由，不领取构建任务 |
| `worker` | 只执行构建和调度，无 HTTP 监听 |
| `proxy` | 只处理应用域名及控制域名上的健康检查，不开放管理接口 |

当使用 `api` 时，至少需一个 `worker` 或 `all` 执行调度。可在可信内网使用独立进程，例如在各节点分别执行下列命令，示例假设已安全注入外部 URL、数据库和区域配置。

```sh
./bin/devport serve -mode api -listen 127.0.0.1:3170
./bin/devport serve -mode worker -workers 4
./bin/devport serve -mode proxy -listen 127.0.0.1:3171
```

将控制域名转入 API，应用通配域名转入 Proxy。长连接断开后需要重新连接，数据库或 Docker 节点的高可用需要部署者自行提供。SQLite 适合单机本地磁盘，不要把 SQLite 文件放在跨主机共享文件系统上。

可按模板选择远程区域。所有构建进程和应用代理都需要能访问相应的引擎。

```sh
export DP_REGIONS='{"east":{"host":"https://docker-east.example.net:2376","cert_dir":"/run/secrets/docker-east"}}'
```

## 资源与数据

工作区使用 `dp-<部署ID>-<工作区ID>` 命名，并校验 `devport.instance`、`devport.workspace` 标签。启动时只查本地镜像并使用解析出的镜像 ID。停止时移除计算容器，命名卷留在创建它们的 Docker 引擎上。工作区删除时才清除对应命名卷。模板版本无法切换已有工作区的区域或类型。

备份需要同时覆盖以下三部分。

1. 元数据。SQLite 可在本机用 `sqlite3 data/platform.db ".backup '/private/backup/platform.db'"`，提前准备受保护的备份目录。在线运行时避免只复制 SQLite 主文件而漏掉 WAL。PostgreSQL 可使用 `pg_dump`，MySQL 可使用 `mysqldump --single-transaction`，也可使用数据库快照。
2. Docker 命名卷。暂停应用写入或停止对应工作区，按部署和工作区标签筛选后使用存储系统的卷快照。备份卷内的项目文件和 DSH Home。
3. SSH 主机私钥、外部 OAuth 数据加密密钥和配置。master 模式还需要每台 VM 的节点私有配置，数据库只保存凭据摘要。与数据库备份分开保存并限制权限。

恢复时先停止相关控制面和构建进程，恢复相互匹配的数据库、密钥、区域映射、卷名及归属标签，再启动控制面。建议在隔离主机演练。请勿让独立复制的测试数据库连接原 Docker 节点，以免沿用相同部署标识管理原资源。

## 安全边界

- Docker 管理权限非常敏感，控制面和远程客户端证书均应按受信基础设施管理。平台不接受宿主目录挂载或特权容器参数。容器使用资源上限、`no-new-privileges` 和 `CapDrop=ALL`。自定义镜像仍可能以容器 root 启动，普通容器没有虚拟机级隔离。
- 只允许可信人员发布模板和管理组，模板命令会在工作区中执行。禁止在模板命令、审计字段、站点公告和浏览器 URL 中写入凭据。代码执行可由 DSH 等应用自身提供，禁用平台终端不会改变第三方应用本身的能力。
- 默认 `none` 网络会阻止容器直接访问外部模型及 Git。显式开启 [DSH 消息 API](api-flow.md) 后，控制面可代工作区所有者向 `https://api.deepseek.com/chat/completions` 发送对话文本。按需限制控制面的出站权限，确保反向代理不记录请求体并为同步回复留出至少 90 秒。在多副本模式下为同一会话保持 API 实例亲和性。
- 开启 `bridge` 后可能访问内网或其他服务，请在 Docker 主机实施出站访问控制。平台没有内置按域名过滤的出口防火墙。
- 生产使用前请根据组织要求增加入口保护、数据库备份、日志保留、漏洞更新、资源隔离和灾备演练。审计日志默认保存在数据库中，数据库管理员具备修改能力。
