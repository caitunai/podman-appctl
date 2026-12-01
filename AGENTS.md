# 仓库协作要求

以下要求适用于本仓库中的 Appnet 工作。范围、网络架构和上线验收以 [APPNET.md](APPNET.md) 为准。

## Go、Cobra 与配置

- 使用 Go 实现 Appnet，交付 Linux 可执行文件 `appnet`。使用 `github.com/spf13/cobra` 构建根命令和子命令，按官方教程组织入口和 `cmd/`。参考 [Getting Started with Cobra](https://cobra.dev/docs/tutorials/getting-started/)。
- 编写、修改、修复或重构 Go 代码时，使用 JetBrains Modern Go Guidelines 技能（`modern-go-guidelines:use-modern-go`）。以 `go.mod` 声明的 Go 版本选择对应指南，优先采用能改善可读性、正确性和运行效率的现代 Go 语法与标准库。技能 CLI 的安装、执行和验证遵守下节的命令执行约定。参考 [JetBrains/go-modern-guidelines](https://github.com/JetBrains/go-modern-guidelines)。
- Cobra 命令负责参数、帮助和退出状态，网络逻辑放在独立的 `internal/` 包。用 `RunE` 返回错误。用 `go.mod` 明确最低 Go 版本和依赖版本，并保存 `go.sum`。
- 使用 `github.com/spf13/viper` 读取 TOML。`/etc/appnet/config.toml` 只保存宿主机配置。Appnet 在部署时维护 root 所有的 `/var/lib/appnet/services.toml`，存储项目、部署 UID、容器名或 Pod 名和固定 IP。校验两类文件的格式版本、必填字段和地址，并拒绝未知字段。
- 首版命令为 `config`、`init`、`install service`、`check`、`attach <service>`、`detach <service>`、`pod`、`ip`、`list`、`snat`、`dnat`、`remove` 和 `status`。配置生成、备份和覆盖由 root 执行。已有配置时，`--new` 先备份再生成独立样例，`--overwrite` 先备份再原子替换。备份或写入失败时保留原配置。
- `config validate [file]` 是只读子命令，只校验宿主机配置。省略文件时检查 `/etc/appnet/config.toml`，指定文件时以调用者自身权限检查候选配置或备份。`config` 管理 TOML 和容器用的 `/etc/appnet/resolv.conf`，`--new` 备份已有文件并生成两份独立样例，`--overwrite` 先备份再替换生效文件。解析文件默认使用对应的 bridge 网关地址，供 rootless Podman 只读挂载。TOML 模板记录配置格式版本 `version = 1`。
- `[host]` 描述默认 bridge 和默认出口设置，`[[bridges]]` 描述额外 bridge 的名称、子网和网关。额外 bridge 的 `lan_interface` 和 `lan_address` 可成对覆盖默认出口配置。指定出口所需的 IPv4 路由和策略规则由宿主机网络管理工具持久化。`config add-bridge` 备份并原子追加配置，生成 `/etc/appnet/resolv.<bridge>.conf`。各 bridge 名称唯一，IPv4 子网不重叠。`init` 和 `check` 默认处理所有配置的 bridge，可用 `--bridge` 选择一座。`init` 启用不同 Appnet bridge 之间的 IPv4 和 IPv6 转发隔离。SNAT、DNAT 和 DNS 按相应 bridge 配置。
- `init` 由 root 执行，负责创建 bridge、配置网关、启用 IPv4 转发并通过 nftables 配置容器子网的出站 SNAT。SNAT 写入 Appnet 自己的 NAT 表，按配置的子网、出口网卡和宿主机 IPv4 生成。`init` 也恢复已登记的 DNAT，流量放行由宿主机防火墙管理。仅在宿主机的 `/etc/resolv.conf` 指向 `/run/systemd/resolve/stub-resolv.conf` 时，才维护 Appnet 自己的 systemd-resolved drop-in，让它在 bridge 网关监听 UDP 和 TCP 53。配置变更或监听缺失时重启 `systemd-resolved` 并验证监听，已就绪时跳过重启。`check` 只读。初始化、接网和清理都应支持安全重试。容器生命周期由 systemd 管理。
- `install service` 由 root 创建 `/etc/systemd/system/appnet.service`，保留已有 unit。创建后打印由管理员手动执行的 `systemctl` 和 `journalctl` 操作步骤。
- 首次部署时，管理员通过 `attach` 提供登记参数，接网成功后写入服务登记。普通 `attach` 读取登记，并在宿主机 `/etc/hosts` 中发布 `<service>.internal` 对应的容器 IPv4。普通 `detach` 清理运行时网络及该服务的 Appnet 域名记录，保留登记和 IP。管理员可用 `detach --remove` 清理网络、删除登记并释放 IP，Podman 对象由部署流程管理。登记和 hosts 更新须串行化和原子写入。只能修改带 Appnet 标记的对应记录。`init` 清理没有对应运行时接网记录的 Appnet 域名。
- 首次登记时在 `--container-name` 和 `--pod-name` 中选择一项。共享网络的 Pod 通过已初始化的 infra 容器接入一对 veth，核对 Pod ID、infra 容器及其 netns。以 Pod 为单位登记固定 IP、域名和 DNAT。清理 Pod 网络前核对整组成员和 infra 都已停止，单个成员重启沿用 Pod 接网。
- 首次 `attach` 可用 `--bridge` 选择额外 bridge 并记录在服务登记中。旧登记使用默认 bridge。已登记服务通过原 bridge 恢复，`attach` 和 `detach` 显式传入的 bridge 必须与服务的接网目标一致。
- 首次 `attach` 和 `pod create` 省略 `--ipv4` 时，在服务登记锁内从所选 bridge 的子网分配第一个可用 IPv4，跳过网络地址、广播地址、网关以及登记或运行时接网记录中的保留地址。接网成功后将地址保存为固定 IPv4，普通 `detach` 保留，永久删除登记时释放。显式 `--ipv4` 继续校验可用范围和冲突。Appnet bridge 的地址由 Appnet 统一登记。
- `pod create <pod>` 必须指定 `--bridge`，以部署 UID 创建共享网络的 rootless Pod，初始化 infra 并自动接网、登记同名 Appnet 服务。管理员入口传入 `--owner-uid`。部署用户经受限 sudo 入口只能以自己的 UID 在明确归属自己的 bridge 上创建 Pod。`pod remove <service>` 由管理员或登记 UID 调用，沿用永久下线清理流程。所有 Pod 删除入口均拒绝仍有运行、暂停或正在停止的业务成员的 Pod，并列出阻止删除的容器。成功结果为版本化 JSON，系统命令和诊断写入 stderr。
- `remove service` 允许管理员和该服务的登记 UID 调用，撤回 DNAT，以登记 UID 删除 Podman 容器或整个 Pod，并清理 hosts、veth 和登记。`remove bridge` 仅接受配置文件中的目标，管理员可删除任一已配置 bridge。部署用户只能删除明确配置了自己 `owner_uid` 的 bridge，且目标上所有登记和运行时接网记录均须属于自己。`owner_uid` 由管理员设置，默认及额外 bridge 各自配置。级联删除前核对接口和端口归属，先备份再清理，成功后发布新配置。默认 bridge 删除后保留 `[host]` 共享设置并记录 `bridge_disabled = true`，支持零 bridge，剩余服务沿用原 bridge。使用登记锁保证操作可串行重试。
- `attach` 和 `detach` 成功时在 stdout 输出一行版本化的 JSON 网络信息。系统命令、命令执行结果和诊断写入 stderr。
- `dnat add <service>`、`dnat remove` 和 `dnat apply` 由管理员或对应服务的登记 UID 管理 IPv4 端口发布，使用独立的 nftables 表及 `/var/lib/appnet/dnat.toml` 持久登记。部署账号新增或替换映射须使用 `1024–65535` 内的空闲宿主机端口。目标为已登记服务的固定 IPv4。默认接收物理设备网卡的入站连接，可排除指定接口。宿主机本地可通过 `127.0.0.1` 和未排除网卡的 IPv4 访问。仅在安装回环地址防护后，才允许在 Appnet bridge 上路由本机回环连接。登记更新与服务移除共用锁。执行 `detach --remove` 前需手动撤回相关映射。
- `snat` 与 `dnat list` 在 Linux 宿主机上为管理员和获授权部署账号提供宿主机级只读查询，以便核对出口配置和端口占用。stdout 输出一行版本化 JSON，系统命令和诊断写入 stderr。查询部分失败仍输出可用结果并返回非零退出码。
- `status` 在 Linux 宿主机上只读查询。管理员可查看全部服务，部署账号可查看自己登记的服务及对应 DNAT。`--project <project>` 和 `status <service>` 仅筛选服务及对应 DNAT，主机和 bridge 状态始终完整查询。报告 bridge、容器和 Pod、接网、SNAT、DNAT、hosts、解析文件及宿主机和服务的实际端口监听。stdout 输出一行版本化 JSON，系统命令和诊断写入 stderr。查询部分失败仍输出可用结果并返回非零退出码。保留已停止或尚未创建的服务，区分状态异常与查询失败。
- `ip <service> [--member <name-or-id>]` 由管理员或登记 UID 经受限 sudo 入口只读查询。核对当前 veth 对端、网络命名空间和固定 IPv4 后在 stdout 输出一行版本化 JSON。Pod 结果列出运行中且共享该接网的业务成员及其 IPv4。未接网、指定成员不可用或查询失败时返回非零退出码，诊断写入 stderr。
- `list pod`、`list bridge`、`list service`、`list project`、`list container`、`list dns`、`list veth` 和 `list snat` 在 Linux 上只读盘点本机 Appnet 资源。管理员可查全部登记，部署账号的工作负载、服务域名和 veth 按 UID 筛选。Pod 和服务显示登记 IPv4、已验证的接网 IPv4、对应域名和 hosts 记录状态。Bridge 显示配置子网、网关、实际 IPv4 和归属该 bridge 的已发布服务域名。项目按本机服务登记归组。容器清单逐个显示独立容器和 Pod 业务成员，`--pod` 按 Pod 服务标识筛选。DNS 对照服务登记和 Appnet 管理的 hosts 记录。veth 按运行时接网记录显示接口和状态。`list snat` 复用 `snat`。stdout 输出一行版本化 JSON，系统命令和诊断写入 stderr。查询部分失败保留可用结果并返回非零退出码。
- 部署账号通过按 root 管理的二进制路径授权一次的 sudo 入口调用 Appnet。保持 `NOSETENV` 和受控的命令环境，由 sudo 提供 `SUDO_UID`。权限按调用方 UID 和资源归属判断。配置生成和写入、`init`、`install service`、首次手工登记及 `detach --remove` 使用管理员 root 入口。带候选路径的 `config validate` 以调用者自身权限运行。系统子进程使用固定的系统路径和受控的环境。
- 把特权操作限定在授权的服务和资源内。核对实际调用方 UID、容器身份及当前 netns，操作经过验证的 netns 句柄。部署账号的工作负载、域名、项目、veth 清单按 UID 过滤。宿主机、bridge、SNAT 和端口占用的只读诊断可供部署检查。

## 命令执行与测试

- 禁止在用户的个人电脑上执行 Appnet 相关命令。这包括 Go 和 Cobra 的初始化、依赖下载、格式化、构建、运行和测试，以及 `podman`、`ip`、`nft`、`systemctl` 等 Appnet 验证命令。Cobra 教程中的命令也由用户自行决定何时执行。
- 禁止自主连接服务器进行 Appnet 构建、部署、诊断或测试，包括 SSH、远程执行接口和远程容器连接。所有实际执行和测试由用户完成。
- 助手可以通过工作区文件工具编辑源码、测试和文档，并提供由用户手动执行的验证步骤。交付时说明适用环境、执行身份、预期结果及回滚步骤，并将待用户执行的验证标记为待验证。
