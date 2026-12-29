# 验证与性能

## 功能验证

本次在 Linux x86-64 / WSL2、Go 1.27.5、Docker Engine 29.5.3 上执行。测试库、账号、容器和卷独立于已有部署。

| 入口 | 实际验证 |
| --- | --- |
| `make check` | Go vet、竞态检测、登录与撤销、越权拒绝、跨组织隔离、组配额、调度与保留期、批量回滚、服务账号、SCIM 和应用票据 |
| `make api-test` | [七步 API 操作](api-flow.md)、邀请注册、普通用户权限、真实 DSH 会话、单次模拟推理与回合校验、停止后拒绝发消息、删除资源 |
| `make api-live` | 使用独立服务进程和临时密钥，真实调用一次 `deepseek-flash`，核对 Harness 中的回复和随机校验串 |
| `make integration` | 本地 DSH 镜像、容器就绪、无会话 401、DSH 原生登录 303、认证 HTML 200、重建后双卷持久化、临时资源删除 |
| `make test`、`make postgres-test`、`make mysql-test` | 分别使用 SQLite、PostgreSQL 17 和 MySQL 5.7 运行同一组双连接池测试。覆盖共享会话、并发配额、构建租约与恢复、外键级联、目录同步、事务回滚、邀请并发注册、通知去重、用量统计与唯一键冲突 |
| `make browser-test` | Chromium 登录、角色和组、策略、创建 DSH、未读通知与清除、终端输入与断开、应用独立 Cookie、WebSocket 数据帧、默认项目、SSH、持久化、手机布局、Alpine、批量停止与清理 |
| `DP_TEST_SPLIT=1 make browser-test` | 同一台主机上 API、构建进程和应用代理分开运行，通过同一测试库协作 |
| `DP_TEST_SPLIT=1 make postgres-browser-test`、`DP_TEST_SPLIT=1 make mysql-browser-test` | 在独立的临时 PostgreSQL 或 MySQL 库上运行浏览器流程，同时检查管理页和 `/api/status` 的数据库类型 |

`go test ./...` 包含本地模拟 OIDC 提供方的签名和 PKCE 验证、一次性回调、组织角色变动、Git OAuth 加密存储与隔离，以及本地临时 HTTPS Git 仓库的克隆测试。需要系统 Git 和 `git-http-backend` 才会执行最后一项。

浏览器测试依赖 Node.js 20 以上、Playwright Core 和 Chromium。服务端本身无需这些工具。以下示例使用独立的依赖目录。

```sh
npm install --prefix /tmp/devport-browser --ignore-scripts playwright-core@1.66.1
export NODE_PATH=/tmp/devport-browser/node_modules
export CHROMIUM_PATH=/path/to/chromium
make browser-test
DP_TEST_SPLIT=1 make browser-test
```

浏览器测试会使用本机 Docker，预先准备 `alpine:latest` 和 README 中列出的 DSH 镜像。如因异常退出而未清理完，脚本会保留并提示独立的数据目录。请核对测试部署 ID 后再清理，切勿按通用名前缀批量删除主机资源。

外部数据库测试需 `openssl` 和相应的本地 Docker 镜像 `postgres:17-alpine` 或 `mysql:5.7`。脚本生成随机密码，使用随机回环端口，退出时停止并删除临时容器。直接运行 `go test ./internal/app` 时请将 `DP_TEST_DATABASE_URL` 留空，除非已为测试单独准备可丢弃的空库。

## 计算节点验收

| 入口 | 验证范围 |
| --- | --- |
| `make check` | 32 条实际 WebSocket 连接、256 次并发复用请求、32 个并发工作区预留、断线重连、调度与暂停分配、认证隔离、凭据轮换、受限操作、流中断与退出码。SSH 测试使用进程内 SSH 服务核对密码、加密私钥、指纹验证顺序、部署包和失败恢复 |
| `make cluster-test` | 需要 Python 3 和可访问的本机 Docker。启动一个独立 master 和 32 个独立 slave 进程，等待全部连接、Docker 正常、每台心跳更新，再重启 master 并检查所有节点重连，最后撤销全部登记 |
| `DP_TEST_WORKSPACES=1 make cluster-test` | 启动 32 个真实 Alpine 工作区，确认分配到 32 个不同的 slave 进程。在 master 重启前后分别对每个工作区执行命令，核对容器主机名与命名卷文件，再回收测试资源 |
| `make integration` | 真实 Docker 上的远端 Alpine 工作区、构建重试、标准流、半关闭、退出码、断线重连、停止、再启动、卷持久化与删除 |
| `DP_TEST_MASTER=1 make api-test` | 使用 WebSocket slave 完成七步 DSH API 流程，模型服务使用测试替身 |
| `make master-browser-test` | 在 SQLite 上完成节点管理与工作区浏览器流程，包括实时状态、凭据重置、指定节点、应用 WebSocket、终端、SSH 和移动布局 |
| `DP_TEST_MASTER=1 make postgres-browser-test mysql-browser-test` | 分别在 PostgreSQL 17 和 MySQL 5.7 上运行相同的 master 浏览器流程 |

进程并发测试中的 32 个 slave 共用一台主机和同一个 Docker 守护进程。默认验证连接、心跳和恢复。带 `DP_TEST_WORKSPACES=1` 的扩展验收共完成 64 次远程命令和数据检查，要求本地已有 `alpine:latest` 及足够资源。该测试未覆盖 32 台独立虚拟机之间的网络差异。

另在一台临时 Ubuntu 24.04 LTS x86-64 虚拟机（systemd 255、Docker 29.2.1）上，以非 root 账号和 `sudo -n` 验证 SSH 安装。通过 SSH 反向端口转发访问启用 TLS 的测试 master，验证证书不受信任时拒绝安装、密码部署、私钥升级、服务被杀后自启、注入启动失败后回滚、节点离线时排队停止、恢复后读取原卷、阻止卸载有绑定的节点、远程及本地卸载和重复清理。另一个独立容器及其数据卷全程保留。此项为独立验收，常规测试不会自动连接外部虚拟机。

## 控制面基准

三轮各自使用新目录和空数据库，每种配置有 1 个本地账号、0 个工作区。每轮先建立登录会话，复用一个 HTTP/1.1 连接预热 12 次，随后顺序请求工作区列表 120 次。每轮分别计算中位数和第 95 百分位，下表再取三轮指标的中位数。内存是进程 `VmRSS`，不包含 PostgreSQL、Docker、浏览器及工作区。空闲值在预热后约一秒采样。启动耗时从创建进程计到首次 `/healthz` 成功，包含新库初始化，不含拉取镜像、创建数据库容器、首次登录和构建工作区。

| 配置 | 二进制 MiB | 冷启动秒 | 预热后 RSS MiB | 请求后 RSS MiB | p50 ms | p95 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Coder v2.39.7 + PostgreSQL 17 | 339.21 | 4.237 | 389.50 | 456.62 | 8.93 | 11.10 |
| DevPort + PostgreSQL 17 | 14.05 | 0.171 | 14.75 | 16.50 | 1.40 | 1.61 |
| DevPort + SQLite | 14.05 | 0.124 | 16.25 | 18.38 | 0.35 | 0.60 |

[逐轮原始结果](benchmark.jsonl) 包括每项的采样数。展示数值来自开发阶段的实测构建，后续代码和静态资源变化会影响文件大小与计时。

两边都使用 3 个构建执行器，Coder 禁用遥测、更新检查、默认 GitHub、STUN 和直连。测试使用本机回环 HTTP、同一版本的 PostgreSQL 和各自的独立库。Coder 使用 `GET /api/v2/workspaces`，DevPort 使用 `GET /api/workspaces`。两者返回结构、功能和启动过程有差异。结果仅代表这些条件下的开销，不能推断任意并发、复杂查询、远程网络和模型推理的性能。

复现时可直接指定自备的 Coder v2.39.7 可执行文件。脚本启动独立的临时实例，使用空的 HOME 和本地数据库，绑定随机回环端口。它不需要现有 Coder 的口令、登录会话和数据库地址。

```sh
make build
python3 scripts/benchmark.py --rounds 3
python3 scripts/benchmark.py --postgres --rounds 3
python3 scripts/benchmark.py --coder /path/to/coder --rounds 3
```

## 工作区列表查询

`internal/app/benchmark_test.go` 在同一 SQLite 组织插入 1,000 个工作区，请求用户拥有其中 4 个，并获准查看另外 2 个。对照路径全量反序列化后执行权限判断。索引路径先按所有者与共享索引筛选，再执行相同权限判断。两者均验证恰好返回 6 个。

```sh
go test -run '^$' -bench WorkspaceVisibility -benchmem -benchtime 1s -count=2 ./internal/app
```

在本次两轮进程内微基准中，全量过滤为 2.86–2.97 ms，索引筛选为 26.1–26.2 µs。含鉴权和 JSON 响应的处理器为 52.4–53.1 µs，不包含 TCP 延迟。该项只比较 DevPort 内部实现。

## 应用代理鉴权

每个应用请求都要验证限时访问授权、登录会话、工作区状态、组织策略和当前权限。通过一次 SQL 关联查询读取，避免三次读取之间的数据变化。以下为同一运行中工作区、相同访问决策的两轮微基准结果，只含鉴权和权限计算，不包含转发或应用程序执行时间。

| 存储 | 原来三次查询 | 一次关联查询 | 每次分配次数变化 |
| --- | ---: | ---: | ---: |
| SQLite | 29.14–29.17 µs | 24.78–24.93 µs | 115 → 76 |
| PostgreSQL 17 | 1.69–1.72 ms | 0.82–0.84 ms | 152 → 86 |

```sh
go test -run '^$' -bench '^BenchmarkAppAuthorization$' -benchmem -count=2 ./internal/app
DP_TEST_BENCH=1 make postgres-test
DP_TEST_BENCH=1 make mysql-test
```

## 未覆盖的场景

多主机故障演练、真实公司 IdP / SCIM、外部 Git SaaS、TLS 负载均衡、异地 Docker 集群、长期压力及其他模型均需在目标环境另行验证。测试没有读取已有部署的用户或工作区内容。
