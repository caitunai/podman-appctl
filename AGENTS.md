# 仓库协作要求

以下要求适用于本仓库中的 Appnet 工作。范围、网络架构和上线验收以 [APPNET.md](APPNET.md) 为准。

## Go、Cobra 与配置

- 使用 Go 实现 Appnet，交付 Linux 可执行文件 `appnet`。使用 `github.com/spf13/cobra` 构建根命令和子命令，按官方教程组织入口和 `cmd/`。参考 [Getting Started with Cobra](https://cobra.dev/docs/tutorials/getting-started/)。
- Cobra 命令负责参数、帮助和退出状态，网络逻辑放在独立的 `internal/` 包。用 `RunE` 返回错误。用 `go.mod` 明确最低 Go 版本和依赖版本，并保存 `go.sum`。
- 使用 `github.com/spf13/viper` 读取 TOML。网络命令的唯一配置来源是 root 管理的 `/etc/appnet/config.toml`。校验配置格式版本、必填字段、地址和服务授权，并拒绝未知字段。
- 首版命令为 `config`、`init`、`check`、`attach <service>`、`detach <service>` 和 `status`。配置生成、备份和覆盖由 root 执行。已有配置时，`--new` 先备份再生成独立样例，`--overwrite` 先备份再原子替换。备份或写入失败时保留原配置。
- `config validate [file]` 是只读子命令，与网络命令共用配置校验规则。省略文件时校验 `/etc/appnet/config.toml`，指定文件时以调用者自身权限校验候选配置或备份。模板记录配置格式版本 `version = 1`。
- `init` 由 root 执行，负责创建 bridge、配置网关及启用 IPv4 转发，首次部署和系统启动复用同一路径。`check` 只读。初始化、接网和清理都应支持安全重试。容器生命周期由 systemd 管理，SNAT 和 DNAT 由宿主机持久化配置管理。
- `status` 为本机只读查询。无参数列出本机配置的全部服务，`--project <project>` 列出该项目的全部本机服务，`status <service>` 查询单项。项目来自服务配置的 `project` 字段。状态查询保留停止或尚未创建的服务，并分别报告容器状态和接网状态。
- 把特权操作限定在 root 管理的配置所授权的服务和资源内。核对实际调用方 UID、容器身份及当前 netns，操作经过验证的 netns 句柄。接网和清理命令只接受已授权的服务标识，日志包含失败环节。

## 命令执行与测试

- 禁止在用户的个人电脑上执行 Appnet 相关命令。这包括 Go 和 Cobra 的初始化、依赖下载、格式化、构建、运行和测试，以及 `podman`、`ip`、`nft`、`systemctl` 等 Appnet 验证命令。Cobra 教程中的命令也由用户自行决定何时执行。
- 禁止自主连接服务器进行 Appnet 构建、部署、诊断或测试，包括 SSH、远程执行接口和远程容器连接。所有实际执行和测试由用户完成。
- 助手可以通过工作区文件工具编辑源码、测试和文档，并提供由用户手动执行的验证步骤。交付时说明适用环境、执行身份、预期结果及回滚步骤，并将待用户执行的验证标记为待验证。
