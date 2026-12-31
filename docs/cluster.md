# 单机与 master + slave 部署

## 如何选模式

| 启动方式 | 职责 | 依赖 |
| --- | --- | --- |
| `devport serve` 或 `-mode standalone` | 一个进程提供控制台、HTTP API、WebSocket、应用代理、调度和 Docker 操作 | 数据库、Docker。默认使用本地 SQLite 和 Unix 套接字 |
| `devport serve -mode master` | 管理身份、模板、工作区、配额、任务、审计、HTTP 和 WebSocket 入口，选择并管理计算节点 | 数据库。无需安装 Docker 或挂载 Docker 套接字 |
| `devport-slave -config …` | 仅上报所在 Linux 虚拟机的资源和 Docker 状态，执行受管工作区的容器、卷、进程和转发操作 | 本机 Docker Unix 套接字、私有配置、到 master 的出站连接 |

`DP_MODE` 与 `-mode` 等效。保留旧的 `all` 作为 `standalone` 的别名。已有 `api/worker/proxy` 拆分模式见[部署与维护](operations.md#多实例和构建节点)。master 自带任务执行与应用代理，忽略 `DP_REGIONS`、`DP_DOCKER_HOST` 和 `DP_DOCKER_CERTS`。slave 不启动 HTTP、SSH 或数据库服务，也不读取站点数据库、用户密码、SSO 或 Git 配置。

每个集群运行一个活动 master。在线连接保存在该进程中，数据库用于保存登记、令牌摘要、工作区归属与任务。请为新集群使用独立的数据库和 `DP_DATA`。更改启动模式不会搬迁旧工作区的命名卷。处理已有工作区时使用原部署模式，避免多个控制面同时管理同一批资源。

```text
浏览器 / CLI ── HTTP(S) 与 WS(S) ──▶ master ──▶ SQLite / PostgreSQL / MySQL
                                      │ ▲
                        部署时通过 SSH │ │ 节点主动发起 HTTPS 检查及 WSS 长连接
                                      ▼ │
                       Linux VM 上的 slave × N
                                      │
                            Docker Unix socket
                                      │
                          工作区容器和本机命名卷
```

## 1. 启动 master

在已安装 Go、C 编译器、Make 和 gzip 的主机上运行 `make build`。主程序内嵌与本次构建架构一致的静态 Linux slave 和转发程序，SSH 安装无需在目标机器下载程序。独立的 `bin/devport-slave` 可用于手动接入。

入口代理与 master 同机时，按[工作区应用子域名](operations.md#工作区应用子域名)配置 DNS、TLS 证书和反向代理。控制台和应用请求都转发到 master 的回环地址 3170 端口。将下方的 `<控制台域名>` 替换为实际主机名。若使用独立的应用域名，将 `DP_APP_HOST` 改为对应的域名后缀。

```sh
export DP_URL='https://<控制台域名>'
export DP_APP_HOST='<控制台域名>'
export DP_DATA=/srv/devport-master
./bin/devport serve -mode master -listen 127.0.0.1:3170 -workers 8
```

- 保留 `Host`、`Origin`、`Authorization`、`X-DevPort-Instance`、`X-DevPort-Probe` 和 `Sec-WebSocket-Protocol`，转发 HTTP/1.1 WebSocket Upgrade。控制接口和 SSH 部署请求建议留出至少 120 秒。禁止记录请求体、认证头和 Cookie。
- 也可用 `-listen 0.0.0.0:8443 -cert /path/fullchain.pem -key /path/private.key` 直接提供 TLS，公开地址及应用域名后缀需带上 `:8443`。确保证书覆盖相应域名，所有 slave 信任签发 CA。
- 本机试用可用 `./bin/devport serve -mode master -data ./master-data`，此时地址默认为 `http://127.0.0.1:3170`。仅回环地址允许明文传输节点凭据。远程 VM 的 `127.0.0.1` 指向它自己，部署到其他主机请使用 VM 能访问的 HTTPS 地址。
- 首次登录使用 `admin` 和 `DP_DATA/admin_password` 中的初始密码，也可在初始化时提供 `DP_ADMIN_PASSWORD`。`-workers` 控制同时执行的构建任务数量，默认 3，范围 1 至 64。它不会限制连接的 slave 数量。

### 为 slave 内嵌信任证书

如果 master 或入口代理使用私有 CA，且 VM 系统尚未信任它，可在构建时指定 CA 的公开证书。使用自签名服务端证书时，也可直接指定该证书。

```sh
make build SLAVE_CA=/path/to/master-ca.pem
```

文件可包含多个 PEM 格式的 `CERTIFICATE` 块。空文件、格式错误或混入私钥都会导致构建失败。slave 在系统信任库基础上追加这些证书，用于 HTTPS 预检、WebSocket 握手和重连，仍会校验有效期和地址中的主机名。master 的 TLS 私钥应仅保存在 TLS 服务端。

独立的 `bin/devport-slave` 和 `bin/devport` 内嵌的 SSH 部署包都会更新。已有节点需要重新部署。轮换 CA 时可先同时内嵌新旧 CA，更新节点后再切换服务端证书。省略 `SLAVE_CA` 且未设置同名环境变量时，构建恢复为仅使用系统信任库，无需 `make clean`。

### 排查 master 运行问题

站点管理员在 master 模式下打开「系统 → 系统日志」，可按级别、来源、节点名或工作区名筛选。最新记录在上方，时间使用浏览器本地时区。页面每 3 秒更新一次，可暂停或手动刷新。接口为 `GET /api/system/logs`。每个 master 进程在内存中保留最近 500 条诊断记录，重启后清空。

节点未上线时，先按节点名查看 SSH 部署、身份验证、WebSocket 预检和首次 Docker 资源报告。若没有认证记录，按时间查看 TLS 握手失败和 HTTP 请求错误。由入口代理终止 TLS 时，请到代理查看握手日志。面板还记录工作区任务、服务启动和后台异常。完整异常堆栈请查看 master 进程的标准错误输出。

## 2. 通过 SSH 安装

![站点管理员查看计算节点、工作区占用和心跳](images/slaves.png)

每台虚拟机只部署一个受管服务。建议每台 VM 使用独立的 Docker 守护进程。准备与 master 构建架构一致的 Linux、systemd、OpenSSH 服务、Docker Engine 和常用工具 `sh`、`tar`、`gzip`、`sha256sum`、`flock`、`cmp`、`install`、`mktemp`。使用能直接登录的 root 或具备非交互式 `sudo -n` 权限的账号。预置模板镜像，平台不会自动拉取镜像或安装 Docker。

1. 在虚拟机可信控制台检查 `sudo docker info` 和 `sudo docker image inspect alpine:latest`。通过 `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` 获取主机公钥的 `SHA256:…` 指纹。若主机未启用 Ed25519，使用协商的 ECDSA 或 RSA 主机密钥的指纹。
2. 用站点管理员账号打开「计算节点 → [SSH 部署](images/ssh-deploy.png)」。输入唯一节点名、目标 IP 或主机名、端口、用户名和已核实的指纹。选择 SSH 密码、私钥或带口令的私钥。SSH 连接由 master 发起，需允许 master 访问该 VM 的 SSH 端口。仅有组织管理员角色无法部署节点。
3. master 在认证前校验主机指纹，通过 SSH 标准输入传送程序、配置、校验清单、服务单元和本地卸载脚本。脚本在独立目录预检架构、Docker、HTTP 身份和 WebSocket 升级，验证原服务归属，使用主机文件锁串行安装。发现目录归属不符或升级时有未知文件会拒绝覆盖。
4. 返回在线后，检查「管理」中的 Docker 状态和资源。若显示「等待连接」，先查看目标服务日志。可对不同名称并行部署，单个 master 最多同时处理 8 项节点变更。同一节点的重复操作返回冲突。

SSH 密码、私钥和私钥口令仅用于本次请求。站点保存节点名、SSH 目标及指纹、创建时间、暂停分配状态和节点凭据摘要。节点配置包含独立的随机令牌，存放在 `/opt/devport-slave/config.json`，权限 `0600`。master 不将 SSH 凭据写入命令行、远端安装包或审计日志。

### CLI 示例

在管理机上设置 `DP_URL`，执行 `./bin/devport login admin`。使用标准输入提交部署 JSON，避免在 shell 参数中放密码。以下示例使用交互式密码输入。替换目标地址、用户和指纹，管道左端需能访问终端。

```sh
python3 - <<'PY' | ./bin/devport api POST /api/slaves/east-vm/deploy -
import getpass, json
print(json.dumps({
    "host": "10.0.0.8", "port": 22, "user": "operator",
    "host_key_sha256": "SHA256:替换为已核实的主机指纹",
    "password": getpass.getpass("SSH 密码 "),
}))
PY

./bin/devport api GET /api/slaves
./bin/devport create demo alpine --slave east-vm
./bin/devport exec demo 'pwd && id'
./bin/devport list
```

使用私钥时，把 `password` 字段替换为 `private_key`，值为完整私钥文本，按需同时提交 `passphrase`。可以用 Python 的 `pathlib.Path.read_text()` 读取受保护的私钥文件。操作字段和返回码见[节点 API](api.md#计算节点)。

## 3. 手动接入

在「计算节点 → 手动接入」生成配置，或使用以下命令。配置只显示一次。请将它与对应的 `bin/devport-slave` 安全地传输到原 VM，确认配置权限为 `0600`，清理中转副本。

```sh
umask 077
cfg=$(mktemp)
./bin/devport api POST /api/slaves '{"name":"manual-vm"}' > "$cfg"
```

在 VM 上执行以下命令。按实际路径调整 `config.json`。默认使用 `/var/run/docker.sock`，可在配置 JSON 中加入 `"docker_socket":"/run/docker.sock"` 指定其他本机 Unix 套接字。

```sh
chmod 0600 ./config.json
./devport-slave -config ./config.json -check
./devport-slave -config ./config.json
```

也可用完整程序 `./devport serve -mode slave -slave-config ./config.json`，或设置 `DP_SLAVE_CONFIG`。手动启动时自行配置进程守护。手动接入和 SSH 托管分别维护，手动节点丢失凭据可在「管理 → 重置凭据」立即吊销旧令牌，保存新配置并在**原虚拟机**上重启服务。请勿复制一份配置到多台主机或将不同节点同时指向同一台 VM，避免重复计算容量和访问错误的卷。

## 4. 调度与故障恢复

- master 把内置模板的 `local` 默认区域映射成 `auto`。新模板可以固定到已登记的节点。自动模板允许在创建时指定 `slave`，省略时按 CPU、内存预留比例较高的一项选择负载最小的可用节点。只选择在线、Docker 正常、未暂停且容量足够的节点。模板所需镜像应提前分发到所有候选节点，或将模板固定到备有镜像的节点。
- 分配与组织配额检查在同一数据库写事务中完成。预留按所有组织和预构建求和，停止或休眠释放 CPU、内存。容量计算使用 VM 总量和模板预留。当前负载、可用内存、根分区空间用于观察，需为系统和其他负载保留余量。
- 工作区在数据库中绑定到初次分配的 VM。重启、模板更新、终端、SSH、Git、应用代理及删除都沿用原节点。离线期间不迁移本地卷。实际运行的容器不依赖持续的 master 连接。若连接断开，请在恢复后重新建立交互会话。
- 每 10 秒探测一次资源和 Docker 状态，探测等待最多 5 秒。连接失效或报告过期会停止新分配。slave 使用带随机抖动的指数退避重连，等待上限 30 秒。安装的 systemd 服务意外退出后等待 5 秒自动重启。
- 临时断线时，已提交的启动、停止、删除任务会保留，稍后在原节点重试。执行中 master 异常退出后，任务最长等待原 120 秒租约到期。重复启动同一构建时校验归属和构建标签，复用已启动的容器。传输失败不会按空容器列表处理。交互命令不会自动重放，未收到进程退出码按中断处理。
- WebSocket 连接由 VM 主动发起，使用 `devport.slave.v1` 子协议并复用多个数据流。每个流仅允许固定的资源探测和工作区操作。没有宿主机任意命令接口或通用 Docker API 代理。Docker 套接字本身拥有很高权限，master 和 VM 应由可信管理员维护，节点令牌与 VM 根权限均须保护。

## 5. 升级、卸载和备份

在「管理 → 重新部署」中重新输入 SSH 凭据。master 只向登记的 SSH 地址和指纹部署，预检查通过后才替换原版本。新令牌首次成功上报后旧令牌失效。启动失败会尝试恢复原程序、配置和服务。若恢复本身失败，先检查 `/opt/.devport-slave.*` 内的备份和系统日志。切勿直接清空安装目录。SSH 连接中断时，请先核实实际服务状态，再对同一目标重试。

```sh
sudo systemctl status devport-slave
sudo journalctl -u devport-slave -n 100 --no-pager
sudo /opt/devport-slave/devport-slave -check
```

1. 在「管理」暂停新分配。已有工作区仍可启动，未分配的预构建由调度器回收。先处理指向该节点的模板。工作区计数跨所有组织，停止的工作区仍有本地卷。
2. 按[备份说明](operations.md#资源与数据)备份数据库、各 VM 的 Docker 命名卷、服务配置和密钥。完成数据迁出或确认不再需要数据后再删除工作区。**删除工作区会删除对应的数据卷。** 仅停止工作区不会解除绑定。
3. 确认绑定数为零，在「SSH 卸载」输入节点名与 SSH 凭据。master 停用服务、删除受管单元及安装文件，成功后撤销登记。卸载失败会保留登记供重试。卸载本身不删除 Docker、镜像、容器或卷。
4. 无法访问 master 时，可直接在受管 VM 上执行 `sudo /opt/devport-slave/uninstall`。手动接入的节点停止自行部署的进程、清理对应文件即可。master 恢复后用「仅移除登记」撤销访问。仅移除登记不会连接 VM。仍绑定工作区的节点如需临时维护，先停服务，维护结束后在原 VM 恢复服务。

验收步骤和范围见[验证与性能](validation.md#计算节点验收)。
