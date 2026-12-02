# Appnet 首版方案

Appnet 面向现有两台 Linux 服务器，网络规划预留第三台。应用继续以 `www` 用户运行 rootless Podman，宿主机负责配置 Linux bridge、veth、路由和防火墙。接入 Appnet 的容器通过内核转发业务流量，绕开 `pasta`。

安装、Pod 部署、开机恢复和故障排查的完整步骤见 [Appnet 运维手册](OPERATIONS.md)。

## 首版交付

- 两台主机上的容器可以分别通过对方的宿主机内网 IP 和发布端口，主动连接对方的服务。容器也能访问局域网里的 Redis、MySQL 等服务。
- 任一宿主机重启或两台同时冷启动后，宿主机网络和 rootless 容器自动恢复，无需用户登录。
- 首次接网时由 Appnet 分配固定 IPv4，也可显式指定。容器重启和换镜像时沿用登记地址。同一 bridge 内可以通信，不同 Appnet bridge 之间禁止直接转发。
- `appnet dnat` 发布宿主机 IPv4 端口。`appnet init` 恢复已登记的入站映射和容器出站 SNAT。

## 功能规划

| 功能 | 首版范围 | 负责组件 |
| --- | --- | --- |
| 配置生成、校验与升级 | 首次安装生成标准 TOML。安装新版后可生成供比对的配置，校验候选配置，或备份后显式覆盖。 | `appnet config` 和 `appnet config validate` |
| 宿主机网络 | 每台主机可使用多座 Appnet bridge。各 bridge 有独立子网，共用宿主机内网出口。首次部署和系统启动时恢复 bridge、网关、转发隔离及 NAT。 | `appnet config add-bridge` 和 `appnet init`，宿主机防火墙负责对外转发放行。 |
| 服务登记与接网 | 首次部署时登记服务并接网。以后按登记的 UID、容器名或 Pod 名及固定 IP 接入 veth，配置 `lo` 和默认路由。 | `appnet attach` |
| 容器清理 | 普通停止时清理运行时网络，保留服务登记供重启使用。永久下线时清理对应登记。 | `appnet detach` |
| 服务状态 | 汇总本机 bridge、已登记服务、接网和端口监听状态，支持按部署项目或服务筛选。 | `appnet status` |
| 跨主机与局域网访问 | 由两端宿主机发布固定内网端口，出站使用各自的宿主机 IPv4 作为 SNAT 地址。地址和域名通过现有配置维护。 | `appnet dnat`、`appnet init`、宿主机防火墙和现有内网 DNS |
| 开机启动与诊断 | 系统服务先初始化并检查本机网络，用户服务再初始化、接网和启动容器。失败时通过退出码和 journal 定位，系统按配置重试。 | `appnet init`、`appnet check`、systemd 系统服务及 `www` 用户服务 |

## 技术选型与命令行

Appnet 使用 Go 1.27.0 或更新版本，交付 Linux 上的 `appnet` 可执行文件。仓库已建立 Go 模块和 Cobra 根命令，子命令按官方教程组织。`cmd/` 负责参数校验、错误和退出状态。配置解析和 Linux 网络操作放在 `internal/` 包。配置使用 Viper 读取 TOML，再用 Go 类型和业务规则校验。Linux 网络操作按需复用宿主机现有工具。Go 和库依赖版本以 `go.mod` 为准。参考 [Getting Started with Cobra](https://cobra.dev/docs/tutorials/getting-started/) 和 [Viper 配置文档](https://github.com/spf13/viper#reading-config-files)。

### 构建 Linux 可执行文件

在目标 Linux 服务器上，以普通用户在仓库根目录运行 `go build -o appnet .`。在其他系统上交叉编译时，设置 `GOOS=linux`，并让 `GOARCH` 匹配服务器架构。服务器的 `uname -m` 若输出 `x86_64`，使用 `amd64`，若输出 `aarch64`，使用 `arm64`。参考 [Go 构建目标说明](https://go.dev/doc/install/source#environment)。

以 `amd64` 服务器为例，macOS 或 Linux shell 可以运行 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o appnet .`。若从 Windows PowerShell 交叉编译，请在临时会话中运行以下命令。

```powershell
$env:GOOS = 'linux'
$env:GOARCH = 'amd64'
$env:CGO_ENABLED = '0'
go build -o appnet .
```

构建产物是供目标 Linux 服务器使用的 `appnet`。如果构建提示 `undefined: unix.Flock`、`undefined: syscall.Stat_t` 或 `undefined: unix.O_NONBLOCK`，先用 `go env GOOS GOARCH` 确认目标系统和架构。

### 首版命令约定

| 命令 | 调用方和时机 | 成功条件 |
| --- | --- | --- |
| `appnet config` | 管理员以 root 身份在首次安装或更新 Appnet 后调用。 | 按指定模式处理 TOML 和容器解析文件，输出生成路径及备份路径。 |
| `appnet config validate [file]` | 管理员在修改配置或升级前调用。以当前调用者权限读取文件，省略 `file` 时检查 `/etc/appnet/config.toml`。 | TOML 可解析，配置版本受支持，宿主机字段和地址符合约定。只读校验文件，适用于宿主机网络尚未初始化时。 |
| `appnet config add-bridge <bridge>` | 管理员增加一座 Appnet bridge，传入 `--subnet` 和 `--gateway`，也可同时传入 `--lan-interface` 和 `--lan-address`。 | 备份生效 TOML，增加 bridge 配置及容器 DNS 文件。 |
| `appnet init` | 管理员以 root 身份首次执行，开机时由 systemd 系统服务再次调用。创建并启用 bridge、配置网关和 IPv4 转发，通过 `nft` 配置出站 SNAT。宿主机使用 systemd-resolved 的 stub 时，配置网关 DNS 监听。 | 本机网络具备容器接网条件，SNAT 规则就绪。重复执行沿用已就绪的资源，遇到网段、接口、NAT 表或监听冲突时报告错误。 |
| `appnet install service` | 管理员以 root 身份安装宿主机初始化服务时调用。 | 创建 `/etc/systemd/system/appnet.service` 并打印手动操作步骤。已有 unit 时停止并保留原文件。 |
| `appnet check` | 系统服务或管理员调用。只读检查宿主机配置、内网网卡、bridge、网关和 IPv4 转发。 | 宿主机网络条件已具备。防火墙和真实业务连通性由验收测试确认。 |
| `appnet attach <service>` | 在单容器或 Pod infra 的 `podman init` 成功后、应用启动前调用。首次部署由管理员提供登记参数，日常启动由 `www` 通过受限入口按服务标识接网。 | 服务的 veth、固定 IP 和默认路由已就绪，`<service>.internal` 已写入宿主机 hosts。首次调用同时保存服务登记。 |
| `appnet detach <service>` | `www` 通过受限入口，在应用停止或启动中断后调用。管理员永久下线服务时使用 `--remove`。 | 已停用且归属明确的网络资源及服务域名已清理。`--remove` 在清理成功后删除服务登记。 |
| `appnet pod create <pod>` | 管理员指定部署 UID，或部署用户经授权在自己拥有的 bridge 上创建。必须传入 `--bridge`，可选 `--ipv4`。 | 创建 rootless Pod，初始化 infra，自动接网并登记同名服务和固定 IPv4。 |
| `appnet pod remove <service>` | 管理员或登记的部署用户永久删除 Pod。所有业务容器必须处于可移除状态。 | 删除 Pod 和该服务的 DNAT、域名、veth、接网记录与登记。阻止删除的业务成员会按名称和状态列出。 |
| `appnet snat` | 管理员和部署用户查询各 bridge 的出站规则。 | 只读输出容器子网、出口网卡、SNAT IPv4 和规则状态。 |
| `appnet dnat add <service>` | 管理员或登记用户发布服务端口，部署用户受宿主机端口权限限制。 | 持久记录映射，并使用 nftables 支持未排除的物理网卡入站流量及宿主机本地访问。 |
| `appnet dnat list` | 管理员和部署用户检查宿主机已登记的 IPv4 端口映射。 | 只读输出协议、宿主机端口、目标服务和地址、排除网卡及规则状态。 |
| `appnet dnat remove` | 管理员或服务登记用户按协议和宿主机端口撤回 Appnet 映射。 | 已撤回映射，后续启动时不会恢复该映射。 |
| `appnet dnat apply` | 管理员或服务登记用户批量新增、替换和撤回 IPv4 映射。 | Appnet 校验整批请求，在需要变更时以一次 nftables 事务更新规则表。 |
| `appnet remove service <service>` | 管理员或服务登记的部署用户永久下线容器或 Pod。 | 删除 Podman 对象和该服务的 DNAT、域名、veth、接网记录与登记。 |
| `appnet remove bridge <bridge>` | 管理员可删除已配置 bridge。获得授权的部署用户只能删除明确归属自己的 bridge，且上面的登记和接网记录都必须属于自己。 | 删除服务和 bridge，更新配置、NAT、隔离与 DNS。 |
| `appnet status` | 管理员和部署用户在部署后或排查故障时调用。可按本机项目或服务筛选。 | 以版本化 JSON 只读显示 bridge、容器和 Pod、接网、NAT、hosts、DNS 和套接字监听状态。 |
| `appnet ip <service> [--member <name-or-id>]` | 管理员或已授权的服务登记用户为应用查询接网地址。 | 确认当前 veth 和固定 IPv4，输出一行 JSON。Pod 结果包含共享此地址的运行中业务成员，可按名称或完整容器 ID 选择。 |
| `appnet list pod`、`appnet list service` | 列出调用者可见的 Pod 或服务。 | 返回登记和已验证的接网 IPv4、域名及其 hosts 状态。 |
| `appnet list bridge`、`appnet list project` | 列出主机配置的 bridge 或调用者可见的项目。 | 返回 bridge 地址和已发布的服务域名，或项目及其服务清单。 |
| `appnet list container [--pod <service>]` | 查看调用者可见的独立容器和 Pod 业务成员。 | 返回容器运行状态、服务、项目、所属 Pod 和 bridge，以及可确认的接网 IPv4 和域名。 |
| `appnet list dns`、`appnet list veth`、`appnet list snat` | 盘点调用者可见的域名和 veth，或本机的 SNAT。 | 返回 hosts 记录对照、veth 对端与接网状态，或已登记的 SNAT 规则及安装状态。 |

接网和清理的唯一位置参数 `<service>` 对应本机服务登记中的唯一标识。Cobra 提供 `--help`，各子命令通过 `RunE` 返回错误。成功退出码为 `0`，参数错误、权限错误及检查或操作失败返回非零退出码。错误信息包含失败环节，涉及容器时标记服务标识，供 systemd 写入 journal。等待超时和重试由 systemd 单元控制。

### 配置生成、校验与备份

`appnet config` 使用通过 `//go:embed` 打包的 [TOML 模板](internal/config/config.default.toml)。模板记录配置格式版本 `version = 1`、默认 bridge 和宿主机网络字段。首次生成、生成新版样例和覆盖均使用本机探测预填网络默认值。管理员确认并补齐参数后运行 `appnet config validate`，再通过 `appnet init` 应用宿主机网络。容器的解析文件使用与 TOML 相同的备份和生成模式。参考 [Go embed 文档](https://pkg.go.dev/embed)。

优先采用本机主路由表中优先级最高的可用 IPv4 默认出口。没有可用默认路由时，仅在恰好一张可用物理网卡具备 IPv4 地址时采用该网卡。遇到同优先级多出口或网卡有多个可用地址时，命令提示需要手动填写的字段。容器子网优先复用可确认的 `br-app` 子网和网关，否则以本机内网 IP 的末段为起点，在 `10.201.0.0/16` 中选择一个与本机接口和已知路由无重叠的 `/24`，默认网关为子网内第一个可用地址。管理员需确认各宿主机使用不同子网，并按实际登记的服务地址配置防火墙。

`[host]` 支持以下可选字段。已有 `version = 1` 的配置省略这些字段时使用默认值，原有 `bridge` 字段仍可指定宿主机 bridge 名称。

| 字段 | 默认值 | 用途 |
| --- | --- | --- |
| `bridge_group` | `1095782478` | 宿主机 bridge 的接口组。`init` 和 `check` 使用它核对归属。 |
| `veth_group` | `1095782486` | Appnet 新建的宿主机端 veth 的接口组。两个组号都使用 `1` 到 `2147483647` 的整数。 |
| `veth_prefix` | `"ap"` | 新建宿主机端 veth 的名称前缀，后面追加 12 位随机字符。前缀为 1 到 3 个 ASCII 字母或数字，以字母开头。 |

当其他工具会按组号或名称前缀批量管理接口时，可在本机配置中选择不同的值。已经存在的 bridge 若更改组号，应由管理员在维护窗口确认归属后调整其接口组，再运行 `sudo appnet check`。已有 veth 保留创建时的组号和名称，`detach` 按运行时记录校验后清理。更改 `veth_group` 后，停止容器并清理旧 veth，再按正常启动流程重新接网。更改 `veth_prefix` 只影响下次新建的 veth。需要回滚时恢复原来的配置，并把已调整的 bridge 组号一并恢复。参考 [Linux 接口组](https://man7.org/linux/man-pages/man8/ip-link.8.html)。

| 调用方式 | 行为 |
| --- | --- |
| `appnet config` | 首次安装时创建 `/etc/appnet/config.toml` 和 `/etc/appnet/resolv.conf`。已有 TOML 且仅缺少解析文件时，只补建解析文件。两个文件都存在时，返回错误并提示使用显式选项。 |
| `appnet config --new` | 先备份已有的 `config.toml` 和 `resolv.conf`，再生成独立的 `config.new.<时间戳>.toml` 和 `resolv.new.<时间戳>.conf`。生效文件保持原样。 |
| `appnet config --overwrite` | 先备份已有的 `config.toml` 和 `resolv.conf`，再用默认值逐个原子替换。已有 TOML 时可以补建缺失的解析文件。重置后核对本机参数和 DNS。 |
| `appnet config validate [file]` | 使用与网络命令相同的配置解码和校验规则。输入按 TOML 解析，包括采用备份后缀的文件。只报告文件本身的错误，并在配置格式版本不受支持时提示支持的版本。 |

两个选项互斥。备份保留原文件内容，分别命名为 `config.toml.bak.<时间戳>` 和 `resolv.conf.bak.<时间戳>`。备份和样例使用 UTC RFC3339 时间戳，遇到同秒重名时追加短后缀。TOML、备份和样例由 root 持有，权限为 `0600`。覆盖前完成两份已有文件的备份。若替换 TOML 失败，命令尝试恢复此前的解析文件，并保留备份供管理员恢复。

解析文件默认以同次生成的 bridge 网关预填 `nameserver`。普通 `config` 为已有 TOML 补建解析文件时，则使用生效 TOML 中的 `host.gateway`。无法确定网关时生成带注释的占位内容，并提示管理员填入容器可达的 DNS 地址。生效的 `/etc/appnet/resolv.conf` 由 root 持有，权限为 `0644`，存放目录默认权限为 `0711`，供 rootless Podman 按已知路径读取。生成生效文件时，命令会检查现有目录是否有其他文件会因补充遍历权限而暴露。

常规升级先用 `--new` 生成新版样例，填写本机参数及 DNS，使用 `config validate` 校验 TOML，确认已备份当前生效配置后再替换。回滚时先校验 TOML 备份，再由管理员将两份备份分别写入同目录的临时文件并原子换回生效路径，恢复 TOML 的 `0600` 和解析文件的 `0644` 权限。配置替换后用 `appnet check` 核对宿主机现状。涉及网段或网关变更时，按宿主机网络迁移处理。

验证 `config` 时，用户可先在选定的 Linux 环境中以普通用户运行 `go test ./...`。测试使用临时目录检查配置生成、备份、覆盖和文件校验。也可执行 `go run . config --help`，确认显示 `validate`、`--new` 和 `--overwrite`。写入实际 `/etc/appnet/` 配置的验收由管理员在试点主机上执行，需要撤回时按上述备份恢复流程操作。

### 多 bridge 与隔离

`[host]` 中的 `bridge`、`subnet` 和 `gateway` 继续定义默认网络。`appnet config add-bridge` 在同一个 `config.toml` 中追加 `[[bridges]]`，每项有自己的 `bridge`、`subnet` 和 `gateway`，也可同时指定 `lan_interface` 和 `lan_address`。省略这两个字段时，继承 `[host]` 的出口设置。接口组设置由所有 bridge 共用。各 bridge 必须有唯一名称和互不重叠的 IPv4 子网。已有额外 bridge 时，`config --new` 和 `--overwrite` 使用现有网络配置生成新版模板，保留服务依赖的网关、子网和出口设置。

例如，默认 `br-app` 使用 `10.201.55.0/24` 时，可以再建一座 bridge。由管理员在试点服务器执行：

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet config add-bridge br-backend --subnet 10.201.56.0/24 --gateway 10.201.56.1
sudo env -u SUDO_UID /usr/local/bin/appnet init --bridge br-backend
sudo appnet check --bridge br-backend
```

`config add-bridge` 只写配置，生成的容器 DNS 文件为 `/etc/appnet/resolv.br-backend.conf`。使用该 bridge 的容器或 Pod 成员应把它只读挂载为 `/etc/resolv.conf`。如果主机使用 systemd-resolved stub，Appnet 会在各 bridge 网关上配置 DNS 监听。默认 bridge 继续使用 `/etc/appnet/resolv.conf`。

首次给独立容器登记时，管理员可在现有 `attach` 命令上加 `--bridge br-backend`，固定 IP 从 `10.201.56.0/24` 分配。Pod 同样使用 `--bridge br-backend`，目标参数为 `--pod-name`。后续 `attach <service>` 和 `detach <service>` 按登记选择 bridge。显式传入 `--bridge` 时，Appnet 会核对它是否与登记或接网记录一致。旧登记仍使用默认 bridge。变更服务所属 bridge 时，先撤回该服务的端口映射、停止服务并执行 `detach --remove`，再按新 bridge 和固定 IP 重新登记。

`init` 默认创建并恢复所有配置的 bridge，适用于开机。`init --bridge` 只创建和配置指定 bridge，SNAT、DNS、隔离以及已就绪 bridge 上的 DNAT 仍按全局配置协调。`inet appnet_isolation` 阻断不同 Appnet bridge 之间的 IPv4 和 IPv6 内核转发。同一 bridge 内的通信、宿主机服务和通过宿主机发布的端口按原有规则处理。`*.internal` 名称仍是宿主机范围的 DNS 记录。一个服务能解析另一座 bridge 上的名称，只说明它能查询宿主机 DNS。

验收时在两座 bridge 各运行一个测试容器或 Pod。先从宿主机确认两端的测试服务可访问，再从一个容器访问另一座 bridge 上的容器固定 IP 和端口，两个方向都应失败。使用 `sudo nft list table inet appnet_isolation` 确认对应规则的计数增加。同时验证同一 bridge 内互通、各自出站 DNS 和 SNAT、已发布端口以及一次开机恢复。

永久下线使用 `appnet remove bridge <bridge>`。该命令会同时删除该 bridge 上登记的容器和 Pod，具体流程见下方的永久下线与验证。

### 服务登记和清理

服务在项目首次部署时登记。`appnet attach` 在首次接网成功时建立 root 管理的 `/var/lib/appnet/services.toml`。`[services.<service>]` 段保存 `project`、`owner_uid`、`ipv4` 以及一个目标字段 `container_name` 或 `pod_name`。额外 bridge 记录在该服务的 `bridge` 字段中。服务标识和固定 IP 各自在本机唯一。目标 ID、netns 和 veth 归属按需记录在 `/run/appnet/`，由启动流程重建。

首次 `attach` 和 `pod create` 省略 `--ipv4` 时，从所选 bridge 的子网按地址顺序分配第一个可用地址。分配在服务登记锁内执行，跳过网络地址、广播地址、网关、已有登记和运行时接网记录占用的地址。所选子网由 Appnet 统一分配。如果同一个子网还有在 Appnet 之外管理的地址，应由管理员协调地址使用。地址池满时命令报错。接网成功后，分配的地址写入服务登记并通过 stdout 的 `ipv4` 返回。

| 操作 | 行为 |
| --- | --- |
| `appnet attach <service> --project <project> --owner-uid <uid> --container-name <name> [--ipv4 <ip>]` | 管理员在 rootless 容器初始化后调用，成功接网后写入登记。相同登记参数可重试，已登记时省略 `--ipv4` 会使用原地址。 |
| `appnet attach <service> --project <project> --owner-uid <uid> --pod-name <name> [--ipv4 <ip>]` | 管理员在 Pod 的 infra 容器初始化后、应用成员启动前调用。在 `--container-name` 和 `--pod-name` 中选择一项。Appnet 给整个 Pod 分配一个固定 IP 和一对 veth。 |
| `appnet attach <service>` | 日常重启或重建时由服务启动流程调用，使用登记中的固定 IP 和容器身份，接网后将 `<service>.internal` 写入宿主机 `/etc/hosts`。 |
| `appnet detach <service>` | 容器停止或启动失败后清理已停用的 veth 等运行时资源和该服务的 Appnet 域名记录，保留登记和 IP 分配。 |
| `appnet detach <service> --remove` | 管理员清理网络和登记时调用。先撤回相关宿主机端口映射并停止目标。清理网络成功后删除登记并释放 IP，Podman 对象由部署流程管理。 |

### 永久下线与验证

试点时选取可删除的容器、Pod 和 bridge，先停止并禁用可能自动重建这些服务的部署单元。Podman 操作按登记的 rootless UID 运行。独立容器和 Pod 都通过 Appnet 服务标识指定。Pod 移除包括其成员。系统命令和执行结果写入 stderr。 [Podman 容器删除](https://docs.podman.io/en/v5.4.2/markdown/podman-rm.1.html) [Podman Pod 删除](https://docs.podman.io/en/latest/markdown/podman-pod-rm.1.html)

部署用户通过 Appnet sudo 入口执行 `sudo /usr/local/bin/appnet remove service <服务名>`，Appnet 按服务登记校验调用者 UID。需要让部署用户删除某座 bridge 时，由管理员在该 bridge 的 `[host]` 或 `[[bridges]]` 段设置 `owner_uid`。`owner_uid` 缺省或为 `0` 的 bridge 由管理员删除。设置了 `owner_uid` 的 bridge 上仍可能有其他用户的历史登记或接网记录，此时部署用户的删除请求会被拒绝。`detach` 适用于只清理自己服务的 veth 和接网状态。以下是管理员入口示例。

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet remove service appnet-http-test
sudo env -u SUDO_UID /usr/local/bin/appnet remove bridge br-backend
```

`remove service` 可停止并删除独立容器。删除 Pod 时，`pod remove`、`remove service` 和 `remove bridge` 均先检查业务成员。发现运行、暂停或正在停止的业务容器时，列出对应名称、ID 和状态并返回错误。Podman 确认删除后，Appnet 撤回该服务的 DNAT、清理 `/etc/hosts` 记录、veth 和接网记录，再删除登记并释放固定 IP。bridge 的 SNAT 和网关 DNS 由同一 bridge 上的服务共用。

`remove bridge` 以 `/etc/appnet/config.toml` 为准。它会检查网桥归属和端口，遇到不受 Appnet 管理的端口会报错。通过检查后，它移除该 bridge 上登记的容器和 Pod，再清理接口、SNAT、DNAT 残留、隔离规则、容器解析文件和对应的 systemd-resolved 监听。撤回最后一个 Appnet 监听后会移除 Appnet 的 resolved drop-in。命令先备份配置文件及对应的容器解析文件，清理成功后才写入新配置。新配置使用标准模板排版。删除默认 bridge 后，`[host]` 写入 `bridge_disabled = true`，清除该 bridge 的 `owner_uid`，剩余 bridge 保持各自的名称与 DNS 文件，新服务登记时须用 `--bridge`。删除最后一座 bridge 后，开机执行 `appnet init` 时可使用零 bridge 配置。

验收时以部署用户执行 `podman container exists` 或 `podman pod exists`，确认目标不存在。以管理员确认服务登记、`/etc/hosts`、`ip link`、`nft list table ip appnet_snat`、`nft list table ip appnet_dnat` 及 `ss -lntup 'sport = :53'` 的对应资源已清理。验证其他 bridge 上的服务和 DNS 仍可用，再重复执行删除命令并确认不会影响其他资源。出现中途失败时，修复日志报告的问题并重试同一命令。宿主机自管的独立出口策略路由按对应网络配置撤回。

恢复 bridge 时，可核对命令打印的备份，确认可以覆盖后续变更后恢复 TOML 和解析文件，再运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init`。已删除的容器或 Pod 需要由原部署流程重新创建、登记和发布端口。

### 接网约定与验收

Appnet 串行校验和更新登记文件，并使用原子替换写入。首次接网或写入失败时回滚本次新增的网络资源，保留已有登记。普通启停入口只接受已授权的服务标识，登记新服务或永久删除登记使用管理员入口。需要更换固定 IP 或容器名时，管理员先按下线流程清理旧登记，再登记新参数。

`attach` 使用以 `--network=none` 创建、已执行 `podman init` 且尚未启动的容器或 Pod infra。此时 `podman inspect` 报告 `initialized`、网络模式 `none` 以及大于 `0` 的 PID。Appnet 以登记的部署 UID 查询本机 Podman，校验目标和网络命名空间的归属，再通过已打开的描述符配置 `eth0`。`detach` 清理前要求目标已停止且 Podman 报告相关 PID 为 `0`，或目标已移除。Pod 接网时核对 Pod ID 和 infra 容器归属，清理时核对整组成员的状态。启动中断时先完成 Podman 清理，再清理 Appnet 网络。运行时归属记录存放在 `/run/appnet/attachments.json`，用于中断重试和识别旧 veth。

首次登记和 `detach --remove` 使用管理员 root 入口。拥有完整 sudo 权限的管理员可用 `sudo env -u SUDO_UID /usr/local/bin/appnet attach demo --project example --owner-uid "$(id -u www)" --container-name demo` 首次登记试点服务并自动分配地址。可传入 `--ipv4` 指定固定地址，或传入 `--bridge` 选择额外 bridge。日常启停使用同一 Appnet sudo 入口执行 `attach demo` 或 `detach demo`，由 Appnet 核对调用者 UID。按归属委托永久下线时使用 `remove service`。

成功时 stdout 只输出一行 `version: 1` 的 JSON 对象。公共字段为 `version`、`service`、`project`、`owner_uid`、`ipv4`、`attached` 和 `registration_removed`。单容器目标有 `container_name` 和可确认的 `container_id`。Pod 目标有 `pod_name`，已接网时还报告 `pod_id` 和 `infra_container_id`。可确认的接网信息另含 `bridge`、`cidr`、`gateway`、`host_interface` 和 `container_interface`。`detach` 中的这些可选字段指刚清理的接网，`ipv4` 仍表示登记中的固定地址。失败时返回非零退出码。`podman`、`ip` 和 `nsenter` 的执行命令、输出和退出状态以及 Appnet 诊断都写入 stderr。

验收时用一项试点服务检查首次接网、启动前重复接网、停止后的重复清理和保留固定 IP。把 stdout 重定向到文件时，预期只有一行 JSON，系统命令日志仍可从 stderr 查看。需要回滚时先停止试点容器，再用 `detach` 清理；确认永久下线后由管理员运行 `detach --remove`。参考 [Podman inspect](https://docs.podman.io/en/v5.4.2/markdown/podman-container-inspect.1.html)、[Linux 命名空间所有者](https://man7.org/linux/man-pages/man2/NS_GET_OWNER_UID.2const.html) 和 [nsenter](https://man7.org/linux/man-pages/man1/nsenter.1.html)。

### 批量更新 DNAT

`dnat apply` 支持可重复的 `--add` 和 `--remove`，每项传入 `服务:协议:宿主机端口:容器端口[:排除网卡...]`。协议为 `tcp` 或 `udp`。用 `--remove` 提供包含排除网卡的完整旧映射，再用同一协议和宿主机端口的 `--add` 提供新映射，即可替换已有发布。撤回已经不存在的映射或重试已经完成的替换时，原命令可以重复执行。同一列表内的重复协议和宿主机端口会使整批校验失败。

部署用户通过 Appnet sudo 入口管理自己登记的服务映射。新增和替换映射时，部署用户可用的宿主机端口为 `1024–65535`，且对应协议的端口须空闲。多个服务之间修改映射时，Appnet 核对批次中各服务的实际登记 UID。管理员可用 `sudo env -u SUDO_UID /usr/local/bin/appnet dnat apply …` 跨部署 UID 管理映射。

Appnet 持有登记锁直至整批应用完成。校验通过后保存待完成快照，应用 nftables 规则及回环设置，再原子发布 `dnat.toml`。重试原命令或由管理员运行 `appnet init` 可恢复待完成批次。恢复前，`dnat list` 和 `status` 会输出已提交的登记并报告 `dnat_pending`，修改映射、释放登记或删除 bridge 的入口会提示先完成恢复。

成功时 stdout 输出一行 JSON，例如 `{"version":1,"added":2,"updated":0,"removed":1}`。计数反映持久登记变化。相同批次执行成功后再重试，三个计数均为 `0`。诊断和命令日志写入 stderr。 [试点验证与回滚](OPERATIONS.md#批量更新-dnat)

当 Appnet 已确认没有待完成的宿主机批次，并在写入前拒绝请求时，会返回非零退出码，在版本 1 JSON 中给出 `"rejected":true`。该回执只描述本次调用。没有明确拒绝回执的失败仍需按原批次恢复。

### NAT 规则列表

在 Linux 宿主机上，获授权的部署用户可执行 `sudo appnet snat`、`sudo appnet list snat` 或 `sudo appnet dnat list`。两个 SNAT 入口输出相同的规则和状态。stdout 是一行 `version: 1` 的 JSON，系统命令和诊断写入 stderr。

- `snat` 在 `items` 中每座已配置 bridge 输出一条记录，包含子网、出口网卡、转换后的源 IPv4 和安装状态。
- `dnat list` 按协议和宿主机端口列出已登记映射，保留暂未生效的映射。每项包含目标服务、容器 IPv4 和端口、排除网卡、规则状态和 `route_localnet`。

顶层 `state` 反映 Appnet nftables 表的状态，`items[].state` 反映各规则或映射的状态。`ready` 表示表与期望一致，`installed` 表示对应规则已安装，`missing` 表示缺少规则表，`drifted` 表示当前规则与期望不一致。查询失败时输出可取得的数据，标记 `complete: false` 并返回非零退出码。应用目标端口监听见 `appnet status`。

### 应用查询服务 IPv4

`appnet ip <service>` 使用 Appnet 登记的服务标识，查询单容器或 Pod 当前已接网的固定 IPv4。结果字段 `ipv4` 是可供应用连接的 Appnet 地址。Pod 的 `members` 中列出实际共享此网络的运行中业务容器，成员的 `ipv4` 等于 Pod 的 `ipv4`。可用 `--member` 指定业务容器名称或完整 ID。Pod 刚完成 infra 接网时也能查询地址，此时 `members` 为空数组。

例如，运行 `sudo /usr/local/bin/appnet ip appnet-ops-demo --member appnet-ops-demo-web | jq -er '.ipv4'` 读取 HTTP 容器接网的 IPv4。应用从部署配置读取服务端口。运维可使用 `appnet status appnet-ops-demo` 查看 `.services[0].listeners.items` 中实际监听的地址和端口。IP 查询失败时退出码非零，诊断只写 stderr。

### 资源清单

部署用户通过 `sudo appnet list <资源>` 查看各 Linux 宿主机的 bridge、SNAT 和自己登记的工作负载。管理员在 root 会话中可查看全部登记。

| 命令 | `items` 内容 |
| --- | --- |
| `list pod` | 登记到 Pod 的服务，包括 Podman 名称、项目、bridge 和 Pod 状态。 |
| `list service` | 调用者可见的登记服务，包括独立容器和以 Pod 为单位登记的服务。 |
| `list bridge` | 每座已配置的 bridge，包含 `subnet`、配置网关 `gateway`、实际地址数组 `ipv4` 及 `domains`。`domains` 列出该 bridge 上与登记 IPv4 一致的 Appnet hosts 记录。 |
| `list project` | 本机登记涉及的项目，包含项目名称和服务名称数组 `services`。 |
| `list container [--pod <service>]` | 已登记的独立容器和登记 Pod 内的业务成员，包含当前状态、所属服务、项目和 bridge。Pod 成员在确认共享已接通的网络后显示该 Pod 的 `ipv4`、`domain` 和 `domain_state`。停止的成员仍列在清单中。 |
| `list dns` | `items` 对照调用者可见的 `.internal` 域名、登记地址 `registered_ipv4` 和 Appnet 管理的 `hosts_ipv4`。`present` 表示匹配，`missing` 表示缺少记录，`mismatch` 表示重复或地址不一致，`orphaned` 表示已无服务登记，`unknown` 表示观察失败。顶层 `listeners` 列出本机 Appnet 的 systemd-resolved drop-in 中声明的 IPv4 网关。 |
| `list veth` | 运行时记录中的宿主机 veth、容器接口、服务、bridge、登记 IPv4 和接网状态。已验证接网的记录含 `ipv4`。宿主机接口消失时显示 `missing`，接口或命名空间与记录不符时显示 `stale`。 |
| `list snat` | 每座 bridge 的出站 SNAT 子网、出口接口、源 IPv4 和规则安装状态。 |

Pod 和服务项都包含 `registered_ipv4`。确认 veth 接网可用时才显示 `ipv4`。`domain` 是对应服务的 `<service>.internal`，`domain_state` 为 `present` 表示宿主机上有与登记地址匹配的 Appnet hosts 记录。服务停止或断开后仍保留清单项，应用可按 `attachment_state` 和 `domain_state` 判断当前可用信息。

即使尚未部署服务，`list dns` 也会报告已配置的网关监听。每项包含 `unit`、`ipv4`、`port`、`tcp`、`udp` 和 `state`；网关与当前 bridge 匹配时还包含 `bridge`。TCP 和 UDP 53 都由 systemd-resolved 的主进程监听时为 `ready`，任一缺失时为 `not_ready`。查询失败时保留配置地址，状态为 `unknown`，对应协议字段为 `null`，命令返回非零。没有 Appnet drop-in 时 `listeners` 为空。

stdout 输出一行带 `version`、`complete`、`items` 和 `issues` 的 JSON，系统命令及诊断写入 stderr。部分查询失败时，仍输出已取得的数据，标记 `complete: false` 并返回非零退出码。具体端口监听和 NAT 检查见 `appnet status`。

### 项目与服务状态

`status` 是 Linux 宿主机上的只读命令，管理员和经 sudo 授权的部署用户均可使用。同一项目分布在多台主机时，在各主机分别查询。

```sh
sudo appnet status
sudo appnet status appnet-http-test
sudo appnet status --project appnet-test >appnet-status.json 2>appnet-status.log
```

无参数时返回调用者可见的登记服务，按项目和服务标识排序。管理员可查询所有服务，部署用户只查询登记在自己 UID 下的服务及对应 DNAT 项。单服务和 `--project` 互斥。这两个筛选只限制 `services` 和 `dnat` 列表，`host` 和 `bridges` 仍报告主机整体状态。Podman 查询以每项登记的 rootless UID 执行。

参数通过命令行校验后，stdout 输出一行 `version: 1` 的 JSON。系统命令、命令结果和诊断写入 stderr。`issues` 中只有失败的组件与资源标识，详细原因在 stderr。

| JSON 字段 | 内容 |
| --- | --- |
| `complete`、`issues` | `complete` 反映查询是否完整。命令读取失败或筛选未匹配时返回非零退出码，同时输出仍可取得的结果，无法确认的状态为 `unknown`。停止、缺失或未接网等已确认状态属于正常查询结果。 |
| `host` | IPv4 转发、Appnet SNAT/DNAT/隔离表与预期规则是否一致，以及宿主机的 TCP/UDP 监听套接字。 |
| `bridges` | 每座已配置 bridge 的状态、实际 IPv4 和端口、出口网卡和 SNAT。`dns` 包含容器解析文件是否存在，以及 systemd-resolved 是否在网关监听 TCP/UDP 53。 |
| `services` | 容器或 Pod 的状态和 ID，Pod 成员的 ID 和状态，登记 IP 和 veth 实际 IP，以及接网、Appnet hosts 记录和已接网目标网络命名空间内的 TCP/UDP 监听。 |
| `dnat` | 每个已登记映射的协议、宿主机端口、目标 IPv4 和端口、排除的网卡、规则状态、`route_localnet` 和目标监听状态。`installed` 表示对应 Appnet 规则已安装，`target_listener` 独立反映目标 IPv4 端口监听。只有 IPv6 通配套接字时返回 `unknown`。 |

接网状态以运行时记录为起点，核对 Podman 对象、宿主机与容器的 veth、当前网络命名空间和登记地址。状态可为 `attached`、`detached`、`link_down`、`stale` 或 `unknown`。普通 `detach` 后，服务继续出现在结果中，DNAT 规则按原登记保留。端口监听来自内核套接字列表，DNAT 发布的端口可以没有宿主机监听套接字。 [iproute2 套接字查询](https://github.com/iproute2/iproute2/blob/main/man/man8/ss.8)

在试点服务器用已接网的容器和 Pod 验证全量、项目和单服务查询。对照 `podman inspect`、`nft list table ip appnet_dnat` 和 `ss -lntu`。验证目标只绑定容器内 `127.0.0.1` 时，映射可以为 `installed`，`target_listener` 应为 `not_listening`。停止并 `detach` 后再次查询，预期 `attachment.state` 为 `detached`，普通 `detach` 保留 DNAT。对一个不存在的项目查询时，验证退出码非零、stdout 仍能解析为一行 JSON、stderr 有诊断。查询本身不写入 Appnet 配置或网络状态。

## 网络规划

| 主机 | 宿主机内网 IP | Linux bridge | 容器子网 | 容器网关 |
| --- | --- | --- | --- | --- |
| `caitun001` | `172.17.37.116` | `br-app` | `10.201.1.0/24` | `10.201.1.1` |
| `caitun002` | `172.17.37.117` | `br-app` | `10.201.2.0/24` | `10.201.2.1` |
| 第三台（预留） | 待分配 | `br-app` | `10.201.3.0/24` | `10.201.3.1` |

部署前核对实际宿主机地址和出口网卡，确认各 Appnet 子网互不重叠，并与现有局域网、VPC、VPN、Podman 网络和路由均无重叠。容器通过 veth 接入各自登记的 bridge，宿主机内网网卡继续承载对外三层转发。

### 跨主机访问与端口发布

`appnet dnat` 用 nftables 将宿主机 IPv4 的入站端口映射到已登记服务的固定 IPv4 和容器端口。调用方只需要知道对方的宿主机 IP 和端口，也可以用现有内网 DNS 指向该宿主机。下面是两边各发布一个服务的示例。

| 发布主机 | 调用方使用的地址 | DNAT 目标 |
| --- | --- | --- |
| `caitun001` | `172.17.37.116:8090/tcp` | `10.201.1.20:8090` |
| `caitun002` | `172.17.37.117:8081/tcp` | `10.201.2.20:8081` |

在管理员的服务器 shell 中执行。以下示例将宿主机 TCP `18000` 映射到 `appnet-http-test` 的 `8000`。

```sh
sudo appnet dnat add appnet-http-test --host-port 18000 --container-port 8000
```

默认协议为 TCP，使用 `--protocol udp` 可以发布 UDP。同一协议和宿主机端口对应一条 Appnet 映射。可重复传入 `--exclude-interface` 排除多个入站接口。例如要排除 `eth1` 和 `eno2`，首次发布时执行：

```sh
sudo appnet dnat add appnet-http-test --host-port 18000 --container-port 8000 \
  --exclude-interface eth1 --exclude-interface eno2
```

Appnet 选择 Linux `/sys/class/net/<接口>/device` 对应物理设备的网卡，包括虚拟机看到的硬件网卡。`prerouting` 规则接收从未排除的物理网卡进入且发往宿主机 IPv4 的连接。宿主机本地通过 `output` 规则连接 `127.0.0.1` 或未排除物理网卡的 IPv4。排除全部物理网卡时，保留 `127.0.0.1` 的本机发布。新增物理网卡或变更地址后，运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init` 更新已登记映射的范围。

本机从回环地址访问容器时，Appnet 将发往容器的源地址转换为 bridge 网关，并在 Appnet bridge 启用 `route_localnet` 以接收回包。启用前先建立入站规则，丢弃从 bridge 收到、源或目的地址为 `127.0.0.0/8` 的报文。撤回最后一个映射时，先恢复 Appnet 改动的 bridge 路由设置，再撤回此规则。参考 [Linux IPv4 路由设置](https://www.kernel.org/doc/html/latest/networking/ip-sysctl.html)。

映射保存在 root 所有的 `/var/lib/appnet/dnat.toml`，应用到独立的 `ip appnet_dnat` 表。`appnet init` 在重启和防火墙全量重载后恢复映射。`add` 失败时若提示映射已保存，可在修复原因后重试相同命令。停机或更换容器时沿用原映射。永久下线服务或修改发布前，先按协议和宿主机端口撤回映射。

```sh
sudo appnet dnat remove --host-port 18000
```

跨主机流量由发起方宿主机做出站 SNAT，再由接收方宿主机做 DNAT 并转发到容器。宿主机防火墙负责允许需要的 `FORWARD` 流量和回程，入站来源可限定为对端宿主机内网 IP。发布前核对宿主机已有监听和 NAT 规则，并确认应用监听容器网卡上的目标端口。已有 NAT 规则若先为连接建立映射，该连接会沿用它。撤回后使用新连接验证，既有连接由连接跟踪保留原映射直至结束或超时。参考 [nftables NAT 行为](https://wiki.nftables.org/wiki-nftables/index.php/Performing_Network_Address_Translation_(NAT))。

验收时运行 `sudo nft list table ip appnet_dnat`，确认规则的入口、协议和目标。从宿主机运行 `curl --connect-timeout 5 http://127.0.0.1:18000/` 和 `curl --connect-timeout 5 http://172.30.9.55:18000/`。再从另一台主机访问 `172.30.9.55:18000` 单独验证物理网卡入站。若有排除网卡，再从该网卡所在网络用新连接验证其地址上的端口未发布。通过 `appnet dnat remove` 撤回试点映射。

Podman 原生 `--publish`（Quadlet `PublishPort=`）通过 Podman 管理的网络发布端口。当前默认使用 `pasta` 时，加上该参数仍会沿用 `pasta` 出站。Appnet 试点容器用 `--network=none` 创建，再接上宿主机管理的 veth，由宿主机 nftables 负责发布端口。这一路径的容器启动配置省略 Podman 原生端口映射。

参考 [Podman 5.4.2 网络选项](https://docs.podman.io/en/v5.4.2/markdown/podman-run.1.html#network-mode-net) 和 [Podman 5.4.2 端口映射实现](https://github.com/containers/podman/blob/v5.4.2/pkg/specgen/generate/namespaces.go#L283-L344)。

### 容器访问其他局域网服务

`appnet init` 在 Linux 宿主机上使用 `nft` 创建并核对专用的 `table ip appnet_snat`。每座 bridge 有一条规则，匹配该 bridge 的容器源子网及对应的 `lan_interface`，将源地址转换为 `lan_address`。例如 `10.201.55.0/24` 经 `eth0` 出站时转换为 `172.30.9.55`。Redis、MySQL 等服务的来源白名单据此配置。目标主机需安装 nftables 命令行工具。

`appnet_snat` 表由 Appnet 的 `Managed by Appnet` 表注释标识。首次创建和配置变化使用单次 nftables 事务，已有规则符合配置时沿用。如果同名表缺少该标识，`init` 报告冲突。出站链优先级为 `101`，排在常规 `srcnat` 优先级 `100` 之后。宿主机已有 NAT 规则若先为连接建立映射，该连接沿用已有映射。宿主机防火墙负责通过 `FORWARD` 放行回程和出站流量。参考 [nftables 链与优先级](https://netfilter.org/projects/nftables/manpage.html#CHAINS) 和 [nftables NAT 行为](https://wiki.nftables.org/wiki-nftables/index.php/Performing_Network_Address_Translation_(NAT))。

试点时由管理员运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init` 和 `sudo nft list table ip appnet_snat`，确认每个子网都匹配正确的网卡和源 IPv4。由部署用户从各 bridge 发起新的 IPv4 连接，例如 `podman exec appnet-http-test curl -4 --max-time 15 https://www.baidu.com/`。若流量命中 Appnet 的 SNAT，对应规则计数会增加，出口网卡抓包可看到源地址为该 bridge 的 `lan_address`。重复运行 `init` 应沿用规则和计数。恢复旧版 Appnet 后，可由管理员确认表注释并运行 `sudo nft delete table ip appnet_snat` 撤回该表。

MySQL、持久化 Redis 的地址固定到实际承载数据的实例。使用现有内网 DNS 或应用配置记录这些地址和端口。

参考 [IPv4 转发配置](https://docs.kernel.org/networking/ip-sysctl.html) 和 [nftables NAT 文档](https://wiki.nftables.org/wiki-nftables/index.php/Performing_Network_Address_Translation_(NAT))。

#### 为 bridge 指定独立的 IPv4 出口

例如，`br-backend` 使用 `10.201.56.0/24`，宿主机的 `eth1` 已配置 `192.168.60.20/24`，上游网关为 `192.168.60.1`。新建时可用以下命令。如果 `br-backend` 已登记，在对应 `[[bridges]]` 中加入 `lan_interface = "eth1"` 和 `lan_address = "192.168.60.20"`，再执行 `init`。

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet config add-bridge br-backend --subnet 10.201.56.0/24 \
  --gateway 10.201.56.1 --lan-interface eth1 --lan-address 192.168.60.20
sudo env -u SUDO_UID /usr/local/bin/appnet init --bridge br-backend
sudo appnet check --bridge br-backend
```

Linux 先选路，之后执行 SNAT。如果内网目标已有经 `eth1` 的路由，访问这些目标会直接命中对应 SNAT。若该 bridge 的其他目标也要经 `eth1`，由管理员在宿主机按容器源子网配置策略路由。以下临时试点规则使用独立的路由表 `201` 和优先级 `12001`。应用前确认两个编号可用，网段和网关与现场一致。该规则只匹配从 `br-backend` 进入宿主机的容器流量。 [iproute2 策略路由](https://github.com/iproute2/iproute2/blob/main/man/man8/ip-rule.8.in)

```sh
sudo ip -4 rule show
sudo ip -4 route show table all
sudo ip -4 route add 192.168.60.0/24 dev eth1 scope link table 201
sudo ip -4 route add default via 192.168.60.1 dev eth1 table 201
sudo ip -4 rule add priority 12001 from 10.201.56.0/24 iif br-backend lookup 201
sudo ip -4 route get 1.1.1.1 from 10.201.56.20 iif br-backend
```

把查询目标和源地址换成实际服务地址和容器固定 IP，预期结果包含 `dev eth1`。由部署用户发起新连接，管理员核对 SNAT 计数和出口抓包。启用了 DNAT 的服务也应从实际客户端所在网络分别验证入站和回程。若强制 `eth1` 出站，其他网卡接到的 DNAT 连接可能无法正常回程，可按实际路由限制 DNAT 入站接口，或由宿主机配置回程路由。 [Linux 反向路径检查](https://docs.kernel.org/networking/ip-sysctl.html)

确认后，通过宿主机的网络管理工具持久化路由表和策略规则。开机时由该工具恢复选路，`appnet init` 恢复 SNAT。若需撤回，删除相应的持久配置和试点规则，将 `[[bridges]]` 中两个出口字段一并删除，再执行 `sudo env -u SUDO_UID /usr/local/bin/appnet init` 恢复默认出口的 SNAT。

```sh
sudo ip -4 rule del priority 12001 from 10.201.56.0/24 iif br-backend lookup 201
sudo ip -4 route del default via 192.168.60.1 dev eth1 table 201
sudo ip -4 route del 192.168.60.0/24 dev eth1 scope link table 201
```

### 加入第三台主机

第三台运行 `appnet init` 恢复自己的 bridge 和出站 SNAT，并由管理员配置所需的内网端口映射。现有主机按需更新访问地址及允许来源。访问 Redis、MySQL 等外部服务时，按需把第三台宿主机内网 IP 加入白名单。扩容沿用宿主机地址通信，各主机只需维护本地容器子网及本机的规则。

## 开机恢复与容器生命周期

### 宿主机网络

`appnet init` 根据 `/etc/appnet/config.toml` 建立配置指定的 bridge。变更前确认内网网卡已启用并拥有配置指定的 IPv4 地址，同时检查本机接口地址和 IPv4 路由是否与容器子网重叠。创建 bridge 时使用配置中的 `bridge_group`，后续据此核对归属。遇到同名的外部接口或配置冲突时停止，由管理员处理。参考 [Linux bridge 接口配置](https://man7.org/linux/man-pages/man8/ip-link.8.html)。

初始化补齐缺少的 bridge、网关、接口启用状态、IPv4 转发和出站 SNAT，并在变更后重新查询确认结果。已完成的步骤可在中断后继续复用。稳定状态下重复执行只读取状态。调用 `ip`、`sysctl`、`nft`、`systemctl` 和 `ss` 时会将命令参数、子进程的标准输出和标准错误以及退出状态写到 Appnet 的标准错误，systemd 会收集到 journal。

在试点主机运行 `sudo appnet check`，可只读验证生效配置、内网网卡和地址、bridge 归属和启用状态、网关、直连路由、子网冲突以及 IPv4 转发。使用配置命令默认生成的文件时，需要对应的读取权限。查询命令和结果写入标准错误。条件齐备时，标准输出显示 `Host network is ready`，退出码为 `0`。条件缺失或冲突时，命令说明原因并返回非零退出码。尚未接入 veth 的空 bridge 可以通过检查。

验收时先记录目标主机的转发状态，以普通用户运行 `go test ./...`，再由管理员在试点主机运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init`。成功时应出现 `Host network is ready`，并能查到配置指定的网关、对应的直连路由和 `net.ipv4.ip_forward=1`。再次运行应只有查询命令。若需回滚试点，先停止使用该 bridge 的容器和自动初始化单元，只删除本次试点创建的 bridge，再根据先前记录及其他业务依赖恢复转发设置。修改 `net.ipv4.ip_forward` 会重置部分 IPv4 内核参数，恢复时同时核对宿主机现有的 sysctl 配置。参考 [IPv4 转发设置](https://docs.kernel.org/networking/ip-sysctl.html)。

管理员运行 `sudo env -u SUDO_UID /usr/local/bin/appnet install service`，创建权限为 `0644` 的 `/etc/systemd/system/appnet.service`。生成的 unit 默认运行 `/usr/local/bin/appnet init`。如果二进制文件安装在其他由 root 管理的位置，先修改 unit 的 `ExecStart`，再按命令打印的步骤校验配置、重新加载 unit、启用并启动服务、查看状态和日志。`systemctl` 和 `journalctl` 均由管理员手动执行。需要撤回开机启动时，运行 `sudo systemctl disable --now appnet.service`。

系统启动时，unit 在 `network-online.target` 之后执行 `appnet init`。默认 unit 同时声明 `After=nftables.service`，如果 nftables 服务参与启动，先加载宿主机规则再建立 Appnet 的 SNAT 表。已安装旧 unit 且用 `nftables.service` 加载防火墙的主机，可通过 `sudo systemctl edit appnet.service` 在 `[Unit]` 中补充 `After=nftables.service`。unit 使用 `Type=oneshot` 和 `RemainAfterExit=yes` 表示初始化成功，失败时按间隔重试。就绪只依赖本机，另一台主机或数据库暂时离线时，本机容器仍能启动。参考 [systemd.service](https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html)。

`appnet init` 从宿主机配置和映射登记恢复 SNAT 与 DNAT。放行规则由现有防火墙加载并持久化。`flush ruleset` 会一并移除回环防护和 bridge 隔离。使用这种方式重载防火墙前，先临时关闭 Appnet bridge 的 `route_localnet`。多 bridge 部署应在重载期间停止相关容器，或在同一批规则中保留隔离。重载后执行 `sudo env -u SUDO_UID /usr/local/bin/appnet init`，由 Appnet 恢复隔离、NAT 和本机转发。验收包括防火墙重载后的隔离与转发，以及 SSH 等宿主机服务仍可访问。

### 容器 DNS

只有 `/etc/resolv.conf` 指向 `/run/systemd/resolve/stub-resolv.conf` 时，`appnet init` 才写入 `/etc/systemd/resolved.conf.d/60-appnet-dns.conf`。文件由 Appnet 管理，使用 `DNSStubListenerExtra` 在 `host.gateway` 的 IPv4 地址监听 UDP 和 TCP 53。其他主机解析模式沿用现有 DNS，由管理员在 `/etc/appnet/resolv.conf` 中填写容器可达的地址。宿主机防火墙如有限制，应允许容器通过 bridge 访问网关的 UDP 和 TCP 53。参考 [systemd-resolved 监听配置](https://www.freedesktop.org/software/systemd/man/latest/resolved.conf.html#DNSStubListenerExtra=)。

首次写入、网关配置变更或监听缺失时，`init` 执行 `systemctl restart systemd-resolved.service`，并核对网关上的两个监听都属于该服务。若重启失败或端口未就绪，`init` 返回错误并保留 drop-in，便于重试。开机或重复执行时，如果 drop-in 和监听已就绪，只查询状态。管理员的其他 resolved 设置可写入独立的 drop-in。

`attach` 接网成功后将 `<service>.internal` 指向登记的容器 IPv4，例如 `appnet-http-test.internal` 指向 `10.201.55.20`。Appnet 在宿主机的 `/etc/hosts` 中标记自己的记录，原子更新文件并保留管理员的其他条目。`detach` 仅删除对应服务的 Appnet 记录。`init` 清理缺少匹配接网记录的 Appnet 域名，避免异常重启后保留上次的容器地址。同一宿主机上的容器通过网关的 systemd-resolved 监听解析这些名字，使用其默认的 `ReadEtcHosts=yes` 即可。修改 hosts 后 systemd-resolved 会自动读取变化。跨主机访问继续使用对端宿主机发布的内网地址和端口。参考 [systemd-resolved 的 hosts 说明](https://www.freedesktop.org/software/systemd/man/latest/systemd-resolved.service.html#Synthetic%20Records)。

新登记的服务名需能组成 DNS 主机名。每段最多 63 个字符，由 ASCII 字母、数字和段内连字符组成，允许以点分段。旧登记中不符合要求的服务仍可接网，并在 stderr 提示未发布域名。若管理员条目或另一服务已使用同名域名，`attach` 报告冲突并保留原条目。此功能在 `/etc/hosts` 是可原子替换的 root 所有普通文件时使用。

由管理员在试点主机运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init`，使用 `sudo ss -lntup 'sport = :53'` 确认网关地址上同时有 UDP 和 TCP 监听，然后从已接网的容器查询实际业务域名。再次运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init`，预期日志中没有 DNS 服务重启命令。已启用 `appnet.service` 的试点主机在计划重启后，应恢复同一网关的监听和容器解析。如需撤回自动配置，先停用调用该功能的自动初始化，删除 `/etc/systemd/resolved.conf.d/60-appnet-dns.conf` 并手动重启 `systemd-resolved`。容器改用其他可达的 DNS 地址后重新验证解析。

验证服务记录时，以原部署用户重建或重新启动测试容器并按正常流程执行 `attach`。在宿主机上运行 `dig @10.201.55.1 appnet-http-test.internal A +short`，预期返回 `10.201.55.20`。停止容器并执行 `detach` 后，再查询时应不再返回该 Appnet 地址。回滚到不维护 hosts 的旧版二进制前，先使用新版 `detach` 清理测试记录，或由管理员删除相应的 `# Appnet managed service` 行。

### Rootless 容器启动

对试点服务启用 `www` 的 systemd linger，由独立的 systemd 用户服务管理容器启动、停止和重试。启动流程如下。

1. 显式等待系统服务 `appnet.service` 就绪，设置超时。`After=` 的排序作用域限于同一个 systemd 管理器，用户服务需要通过系统服务状态检查等待宿主机网络。
2. 以 `www` 身份使用 Podman，按需创建 `--network=none` 的容器，再用 `podman init` 完成初始化，取得本次启动所用的 netns。
3. 通过管理员设置的受限特权入口调用 `appnet attach <service>`，将 veth 的宿主机一端接入 `br-app`，在容器 netns 中启用 `lo` 和 veth，配置固定 IPv4 地址和默认路由。按本次启动的 netns 检查或建立连接。
4. 接网成功后再启动应用，由 systemd 监督容器生命周期。等待或接网失败时，本次启动失败并写入 journal。为用户服务设置重试间隔和启动速率限制，使开机阶段的暂时失败可以恢复。

内核网络资源由宿主机启动配置及容器启动流程重建。容器停止后通过 `appnet detach <service>` 清理归属明确的运行时资源。容器重启或替换时依据持久登记对新 netns 重新接网。重复启动或接网中断后重试，应能处理本服务残留的 veth，避免重复接口或误清理仍在使用的资源。应用连接远端依赖的重试由应用或其 systemd 服务管理。

使用 `--network=none` 创建容器时，加上 `-v /etc/appnet/resolv.conf:/etc/resolv.conf:ro`。以部署用户身份用 `test -r /etc/appnet/resolv.conf` 确认能读取文件，再按正常接网流程启动容器并测试实际业务域名。使用 bridge 网关作为 DNS 地址时，先确认网关上的 DNS 监听已就绪。若需撤回此配置，在重建容器时去掉该挂载。`--network=none` 与 Podman 的 `--dns` 参数互斥。

参考 [systemd linger](https://www.freedesktop.org/software/systemd/man/latest/loginctl.html)、[Quadlet 的启动依赖](https://docs.podman.io/en/v5.4.2/markdown/podman-systemd.unit.5.html#implicit-network-dependencies)、[Podman 的手工接网示例](https://containers.github.io/podman.io_old/old/community/meeting/notes/2021-10-05/Podman-Rootless-Networking.pdf#page=7) 和 [Podman DNS 参数](https://docs.podman.io/en/v5.4.2/markdown/podman-run.1.html#dns-ipaddr)。

### Rootless Pod 接网试点

新部署使用 `appnet pod create` 创建 `--network=none` 的 rootless Pod，初始化 infra 并自动 attach。选定的 bridge 须先通过 `appnet init` 初始化。命令在 stdout 输出和 `attach` 相同的 JSON，日志写入 stderr。以下示例使用 `www`，由 Appnet 自动分配 IPv4。 [Pod 运维流程](OPERATIONS.md#4-创建接网和启动-rootless-pod)

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet pod create appnet-ops-demo \
  --bridge br-app --project appnet-demo --owner-uid "$(id -u www)"
```

已有手工创建的 Pod 可继续用 `attach --pod-name` 登记。以部署用户执行 `podman pod inspect --format '{{.InfraContainerID}}' <pod>` 找到 infra ID，再执行 `podman init <infra-id>`。此时 `podman container inspect` 应报告 `initialized`、`none` 和大于 `0` 的 PID。参考 [Podman Pod 创建](https://docs.podman.io/en/v5.4.2/markdown/podman-pod-create.1.html) 和 [Podman Pod inspect](https://docs.podman.io/en/v5.4.2/markdown/podman-pod-inspect.1.html)。

试点服务器上的 `appnet-pod-probe` 已完成 infra 初始化时，可以直接添加应用和探针两个成员。以下 `10.201.55.21` 和 TCP `18001` 是示例，登记前确认两者空闲。Pod 成员使用 `--pod` 加入共享网络，需要 Appnet DNS 的成员按常规挂载 `/etc/appnet/resolv.conf`。

```sh
pod=appnet-pod-probe
podman create --pod "$pod" --name "${pod}-web" --pull=never \
  --stop-signal SIGINT --tmpfs /srv/appnet-http \
  --volume /etc/appnet/resolv.conf:/etc/resolv.conf:ro \
  --entrypoint python3 localhost/local/python:1 \
  -m http.server 8000 --bind 0.0.0.0 --directory /srv/appnet-http
podman create --pod "$pod" --name "${pod}-client" --pull=never \
  --stop-signal SIGINT --volume /etc/appnet/resolv.conf:/etc/resolv.conf:ro \
  --entrypoint python3 localhost/local/python:1 -c 'import time; time.sleep(86400)'

sudo env -u SUDO_UID /usr/local/bin/appnet attach "$pod" \
  --project appnet-test --owner-uid "$(id -u)" --pod-name "$pod" --ipv4 10.201.55.21
podman pod start "$pod"
podman exec "${pod}-client" python3 -c \
  'import urllib.request; print(urllib.request.urlopen("http://127.0.0.1:8000/", timeout=5).status)'
curl --connect-timeout 5 http://10.201.55.21:8000/
sudo appnet dnat add "$pod" --host-port 18001 --container-port 8000
curl --connect-timeout 5 http://127.0.0.1:18001/
```

接网结果应含一个 `host_interface`、已登记的 `pod_name`、当前 `pod_id` 和 `infra_container_id`。Pod 内探针应通过 `localhost` 得到 HTTP `200`，宿主机可通过固定 IP 和发布端口访问，`<service>.internal` 解析为该 Pod 的固定 IPv4。重启单个成员后重复上述访问检查，Pod 的 veth 应继续可见。两个成员需要各自监听不同端口时，可用多个 `appnet dnat add` 命令将宿主机端口发布到同一个 Pod 的各个目标端口。

测试整组重启时，执行 `podman pod stop "$pod"`，再执行普通 `sudo appnet detach "$pod"`。确认 infra 已停止后重新执行 `podman init <infra-id>`、`sudo appnet attach "$pod"` 和 `podman pod start "$pod"`，原 IP、域名和端口映射应恢复。卸载试点时，停止 Pod 和对应的部署 unit，再由管理员执行 `sudo env -u SUDO_UID /usr/local/bin/appnet pod remove "$pod"`。该命令会自动撤回端口、detach 及删除登记。回滚到早于 Pod 支持的 Appnet 前，先用支持 Pod 的版本清理相关登记。

### 配置与权限

- `/etc/appnet/config.toml` 由 root 管理。`[host]` 记录 bridge、子网、网关、内网网卡和地址，以及可选的接口组号和 veth 命名前缀。使用独立的 Viper 实例读取固定路径并用 `UnmarshalExact` 拒绝未知字段。`config validate` 仅校验宿主机配置。参考 [Viper UnmarshalExact](https://pkg.go.dev/github.com/spf13/viper#Viper.UnmarshalExact)。
- `/var/lib/appnet/services.toml` 由 Appnet 以 root 身份维护，文件权限为 `0600`，使用独立的格式版本 `version = 1`。部署时校验固定 IP 属于宿主机容器子网，并检查地址和容器身份冲突。新增端口发布时，由管理员核对宿主机监听和已有映射。
- 为部署账号在 sudoers 中按 Appnet 二进制路径授权一次，通过 sudo 的 `SUDO_UID` 识别调用者。宿主机配置写入、`init`、`install service`、手工首次登记和 `detach --remove` 使用管理员 root 入口。接网校验容器身份和 netns，操作使用已验证的命名空间句柄。 [统一 sudo 授权](OPERATIONS.md#61-配置受限-sudo)
- 资源清单中的服务、项目、Pod、容器、veth 和域名记录按部署 UID 展示。为部署检查保留全机 bridge 与 NAT 盘点。诊断可能包含宿主机接口和 Appnet NAT 规则。
- 清理前根据 `/run/appnet/` 的记录和当前系统状态重新校验资源归属，避免旧容器的清理操作影响新容器。
- 同一部署 UID 下的容器视为同一信任域。试点容器按业务需要削减权限，尤其是 `CAP_NET_ADMIN` 和 `CAP_NET_RAW`。宿主机服务和跨主机流量通过现有防火墙限制来源和端口。

## 与 appctl 的衔接

| 操作 | 负责方及命令 |
| --- | --- |
| 配置宿主机、创建 bridge、恢复开机规则 | 管理员或系统 unit 运行 `config`、`init` 和 `check`。 |
| 首次分配固定 IP | 管理员初始化目标后运行带登记参数的 `attach`。 |
| 启停或重建已登记的独立容器 | appctl 生成的用户单元执行 `create → init → sudo appnet attach → start`，以 `sudo appnet ip <登记名>` 核对容器 ID、bridge 和 IPv4 后向 systemd 报告就绪，停止后调用普通 `detach`。 |
| 启停或重建 Pod 成员 | 启动前检查 `sudo appnet ip <Pod 登记名>`，启动后加 `--member <容器名>` 核对正在运行的成员与 Pod 共享 IPv4。整组的 `attach`、`detach` 由 Pod 的运维流程或用户单元调用。 |
| 项目托管 Pod | `appctl deploy --managed-pod` 直接加入已有 Pod。目标缺失时按所选 bridge 调用 `sudo appnet pod create`，支持自动分配或显式指定 IPv4。appctl 保存返回的固定地址，并安装负责 infra 接网与启动的 systemd 用户单元。`appctl remove <项目> --pod` 经归属检查后调用 `sudo appnet pod remove`。 |
| 发布或撤回 Compose 端口 | appctl 用 `sudo -n appnet dnat list` 核对宿主机端口登记，把本次变更记录在项目清单中，再调用一次 `dnat apply`。重试时优先重放未确认批次，收到成功回执后更新端口归属。 |
| 查看网络与端口监听 | `appctl appnet-status` 调用 `sudo appnet status`。宿主机状态和 bridge 信息可随过滤后的服务一起查询。 |
| 永久释放 IP 或删除 bridge | 管理员在容器下线后使用 `detach --remove` 或 Appnet 的管理员 `remove` 命令。 |

appctl 按登记的 bridge 选择解析文件，把它只读挂载到容器的 `/etc/resolv.conf`。独立容器的启动由 appctl 生成的 systemd drop-in 接管，保留 Quadlet 生成的容器参数。已有 Appnet Pod 通过 `--pod` 或 Compose 顶层 `x-appctl-pod` 加入。 [部署、验证与回滚](OPERATIONS.md#使用-appctl-部署) [Quadlet 5.4.2 生成逻辑](https://github.com/containers/podman/blob/v5.4.2/pkg/systemd/quadlet/quadlet.go)

## 开发计划

| 阶段 | 交付内容 | 进入下一阶段的条件 |
| --- | --- | --- |
| 0. 验证接网路径 | 提供单机试点步骤。由用户在目标 Linux 上用实际的 `www`、Podman、crun 和 user namespace 设置，验证 `create --network=none → init → 接入 veth → start`。 | 初始化后能识别本次容器的 netns，应用启动后能通过固定 IP 入站并访问局域网。容器重建后可以再次接网。若失败，先定位权限或 Podman 生命周期差异。 |
| 1. 配置管理、宿主机初始化与检查 | 引入 Viper，读取并校验 TOML。实现 `appnet config`、`appnet config validate`、默认模板、`appnet init` 和只读 `appnet check`。 | 配置可首次生成、生成新版样例及备份后覆盖。文件校验可以在网络尚未初始化时运行。首次初始化能创建 bridge、设置网关并启用转发，重复运行保持正常状态。 |
| 2. 服务登记、容器接网与状态 | 实现 `/var/lib/appnet/services.toml`、`attach`、`detach` 和只读 `status`，覆盖容器身份校验、网络资源归属和失败回滚。 | 首次部署自动添加登记。普通停止或重启保留固定 IP，永久下线清理登记。遇到未授权调用、地址冲突或归属不符时拒绝操作。用户在单机验证多服务项目。 |
| 3. 单机开机与回滚 | 提供运行 `appnet init` 的系统单元、容器用户单元及部署和回滚步骤。 | 无人登录时单机冷启动成功，网络就绪延迟可自动恢复。验证异常退出、镜像替换和撤回到原 Quadlet。 |
| 4. 两台主机试点 | 每台接入一项服务，配置固定端口并执行双向通信、冷启动和性能验收。 | 完成下表的两台主机验收，记录确认的兼容环境和 CPU、延迟基线，再决定逐步迁移。 |

阶段 0 需要记录 `podman init` 后如何定位 netns、应用启动后是否沿用该 netns，以及应用退出状态能否传递给 systemd。用实测结果确定阶段 2 的 namespace 获取和清理方式。参考 [podman init](https://docs.podman.io/en/v5.4.2/markdown/podman-init.1.html) 和 [podman start](https://docs.podman.io/en/v5.4.2/markdown/podman-start.1.html)。

## 上线验收

构建、运行、部署和测试由用户在其选定的环境中手动执行，网络与 systemd 验收在目标 Linux 主机上进行。开发助手可以编辑源码、测试和验收步骤。禁止开发助手在用户个人电脑上运行 Appnet 相关命令，也禁止自主连接服务器进行构建、部署或测试。交付时给出用户可执行的步骤和预期结果，记录尚待验证的项目。执行边界见 [AGENTS.md](AGENTS.md)。

| 场景 | 通过条件 |
| --- | --- |
| 配置首次生成与升级 | 默认配置可人工审阅和修改。已有配置时默认调用保留原文件。`--new` 先备份再生成新版样例，原配置保留。`--overwrite` 先备份再替换，备份或写入失败时原配置仍可用。 |
| 配置校验与恢复 | 分别校验生效文件、新版样例和备份。有效配置成功，格式错误、不支持的版本或地址冲突返回具体字段或原因。校验前后文件和网络状态一致，使用有效备份可手动恢复。 |
| 首次初始化与重复执行 | 首次执行 `appnet init` 后 bridge、网关、转发和 SNAT 就绪。再次执行沿用同一条 SNAT 规则，已接网容器保持连通。遇到冲突时报告原因并保留其他网络资源。 |
| 服务登记与永久下线 | 首次接网创建服务登记，重新生成宿主机配置、普通停止和主机重启后均保留登记。管理员永久下线后清理对应登记和 IP，不影响其他服务。 |
| 项目与服务状态 | 用一个包含多个服务的项目验证全部、项目和单服务视图。项目视图排除其他项目的服务，保留停止和未创建的服务。容器运行但未接网时可独立识别。未知项目和查询失败返回明确错误。 |
| 同机及局域网访问 | 同一 bridge 上的容器互通。容器能用实际地址或业务域名发起 Redis、MySQL 等连接。 |
| 跨主机双向通信 | 两边容器分别通过对端宿主机的内网 IP 和发布端口主动建立新连接，覆盖实际使用的协议。 |
| 无人登录时冷启动 | 分别重启任意一台，再同时重启两台。宿主机网络和端口映射先恢复，随后容器自动启动，原地址可继续用于双向通信及局域网访问。 |
| 宿主机网络启动延迟 | 容器等待本机网络就绪。超时或接网失败可从日志定位，网络恢复后容器可自动重试启动。 |
| 容器重启和更新 | 异常退出、换镜像和接网中断后重试，固定 IP 恢复，业务可以重新连接，bridge 上的接口没有重复。 |
| 防火墙重载和回滚 | 正常重载后实际转发仍可用。停止试点并撤销相关配置、恢复原有 Quadlet 后，业务可回到原 Podman 网络，数据挂载可继续使用。 |
| 性能对比 | 用同一主机、镜像、业务负载及吞吐量，与现有 `pasta` 路径对比宿主机总 CPU 和 P95 延迟，确认纳入试点的出站和跨主机流量确实绕开 `pasta`。 |

容器启停和日志由 systemd 与 journalctl 处理，端口映射由 `appnet dnat` 管理，流量放行由现有防火墙维护。配置恢复使用备份和手动回滚步骤。

确实需要跨主机访问容器 IP 或保留容器源 IP 时，再评估静态路由和 SNAT 豁免。跨主机地址协调、服务注册表、动态 DNS 视图、通用端口 CLI、常驻修复进程和多发行版适配留待出现实际需求时再评估。
