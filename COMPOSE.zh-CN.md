# appctl 的 compose.yml 编写指南

[English version](COMPOSE.md)

适用于 appctl 4.2、Linux 上的 rootless Podman 和 systemd 用户服务。appctl 用 Podlet 将 Compose 转成 Quadlet，再由 systemd 管理容器。能被 Docker Compose 读取的配置，需要同时通过当前 Podlet 的转换、appctl 的检查和宿主机 Quadlet 的加载。默认转换目标为 Podman 5.4，可用 `APPCTL_PODMAN_VERSION` 指定宿主机和 Podlet 均支持的版本。 [Podlet 文档](https://github.com/containers/podlet#compose) · [Podman 5.4.2 Quadlet 文档](https://docs.podman.io/en/v5.4.2/markdown/podman-systemd.unit.5.html)

## 文件位置和服务定义

- `appctl deploy APP` 和 `appctl inspect APP` 在 `$APPCTL_BASE_DIR/APP/` 下查找 `compose.yml` 或 `compose.yaml`。根目录默认为 `/var/www`，例如 `appctl deploy demo` 会在 `/var/www/demo/` 中查找。两个文件同时存在时优先读取 `compose.yml`。目录名决定 appctl 的项目名，Compose 顶层 `name:` 可省略。
- `services:` 是顶层映射，至少定义一个常驻容器服务。所有服务都要填写 `image:` 和 `pull_policy: never`。使用已构建的镜像。appctl 在部署阶段负责拉取缺少的镜像，`appctl deploy APP --pull` 可主动检查镜像更新。 [Compose 服务规范](https://compose-spec.github.io/compose-spec/05-services.html)
- 服务名、显式的 `container_name` 及生成的网络和卷名称用静态名称。建议用字母、数字、连字符，开头用字母或数字。同一部署账号下的不同项目需要避开容器名、Quadlet 文件名、systemd 单元名及网络和卷名冲突。项目名不会自动为这些名称加前缀。
- 可选的 `platform:` 用 `linux/架构` 格式，例如 `linux/amd64` 或 `linux/arm64`。镜像需有对应架构。示例里的端口映射和容易被 YAML 解释成布尔值或数字的环境变量值都用引号包起来。

下面是普通 Podman 部署的完整示例。把它保存为 `demo/compose.yml`，并在同一目录创建 `html/`，其中可放一个 `index.html`。

```yaml
# 供 appctl deploy 使用。直接在 services 下声明服务。
# 镜像在部署前构建，每个服务写 pull_policy: never。
services:
  demo-web:
    image: docker.io/library/nginx:1.28-alpine
    pull_policy: never
    ports:
      - "127.0.0.1:18080:80"
    volumes:
      - "./html:/usr/share/nginx/html:ro"
```

appctl 接受 Podlet 输出的 `.container`、`.network` 和 `.volume`。需要构建镜像时，请在部署前完成构建和发布。一次性任务、`Type=oneshot`、自定义单元别名和任意 Podman 命令行参数都超出这条部署流程的支持范围。Compose 服务生命周期由 systemd 执行，启动顺序以生成的单元依赖为准。应用可用性需用实际探针核对。

## Compose 扩展字段和 YAML 锚点

`appctl deploy` 和 `appctl inspect` 支持顶层的通用 `x-*` 扩展及其 YAML 引用，例如 `x-runtime: &runtime` 和 `<<: *runtime`。如果 Podlet 报顶层扩展不支持，appctl 用 PyYAML 保留引用的内容，移除传给 Podlet 的文档中的顶层扩展，然后重新转换。源文件保留原样。单独一行的 `x-appctl-pod: POD` 仍由 appctl 在转换前处理。单独执行 `podman compose` 时，扩展支持由其外部 Compose provider 决定。 [Podlet 转换代码](https://github.com/containers/podlet/blob/main/src/cli/compose.rs#L90-L151) · [Compose 扩展规范](https://compose-spec.github.io/compose-spec/11-extension.html) · [Podman Compose 文档](https://docs.podman.io/en/v5.4.2/markdown/podman-compose.1.html)

使用这些扩展时，在服务器为运行 appctl 的 Python 安装 PyYAML，例如 Debian 上由管理员安装 `python3-yaml`。直接在 `services:` 下声明的普通项目可以继续使用标准库环境。

下面展示如何在服务里复用运行设置。示例在同目录的 `compose.env` 读取 `DIRECTIVE_IMAGE`。镜像应在部署前构建并可供部署账号使用。部署文件显式写 `pull_policy: never` 并省略 `build:`，即使 Podlet 能将 `build:` 转成 `.build` 文件，appctl 也只接受容器、网络和卷的 Quadlet 输出。

```yaml
# 供 appctl deploy 使用。共用配置保存在 x-runtime，由 appctl 处理。
# 镜像在部署前构建。部署文件使用 image 和 pull_policy: never，省略 build。
x-runtime: &runtime
  image: "${DIRECTIVE_IMAGE:?Set DIRECTIVE_IMAGE}"
  pull_policy: never
  restart: unless-stopped
  read_only: true

services:
  directive:
    <<: *runtime
```

## 网络和端口

| 部署方式 | 怎么选择 | Compose 中的端口和网络 |
| --- | --- | --- |
| 普通 Podman 容器 | `appctl deploy APP`，没有项目 Pod 或已保存的 Appnet 选择 | 可以定义普通 Compose 网络，也可以用 `ports:` 发布端口，例如 `"127.0.0.1:18080:80"`。 |
| 加入已有普通 Pod | 顶层 `x-appctl-pod: POD` 或命令行 `--pod POD` | 成员沿用 Pod 的网络。省略成员的 `ports:`，宿主机端口在创建 Pod 时配置。 |
| 加入已有 Appnet Pod | 同样使用 `x-appctl-pod: POD` 或 `--pod POD`。Pod 要属于部署账号，已登记且接网正常 | 服务共享 Pod 的 IPv4。成员的 `ports:` 由 appctl 转换为 Appnet DNAT。 |
| Appnet bridge 上的独立容器 | `appctl deploy APP --bridge BRIDGE`。管理员预先通过 Appnet 创建并初始化 bridge，并登记容器 | 每个容器使用自己的登记 IPv4。服务的 `ports:` 同样转换为 Appnet DNAT。 |

- `x-appctl-pod` 与 `services` 同级，顶格写在单独一行，只能出现一次。值填写 **Podman Pod 名称**，整个项目的服务加入同一个 Pod。显式命令行选择优先，Pod 缺失时可用 `appctl deploy APP --managed-pod POD --bridge BRIDGE` 按需创建并接网。
- 选择 Pod 或 Appnet bridge 时，省略 Compose 中顶层和服务下的 `networks:`、`network_mode:`、DNS 覆盖、静态 IP 和网络别名。Appnet 模式下，appctl 会把 bridge 的解析文件只读挂载到容器的 `/etc/resolv.conf`。同一 Pod 的服务共享网络，每个服务应使用各自的监听端口。
- `expose:` 不发布宿主机端口。Appnet 模式下，用 `"宿主机端口:容器端口"` 或 `"宿主机端口:容器端口/udp"` 声明固定映射，省略协议时为 TCP。也接受 `0.0.0.0:` 前缀。指定某个宿主机或 Pod IPv4、IPv6、随机宿主机端口、端口范围均不适用于 Appnet 发布。
- 部署账号新增或替换 Appnet 映射时，宿主机端口须在 `1024–65535` 内并且空闲。同一协议下的宿主机端口只能对应一个映射。Appnet 在符合条件的物理网卡上处理入站流量，实际可访问范围还受宿主机防火墙影响。
- 后续部署可沿用项目保存的 Pod 或 bridge。要退出外部 Pod，删除 Compose 中的 Pod 声明并部署一次 `--default-network`。独立容器更换或离开 Appnet bridge 前需先移除原部署单元。 [部署及网络迁移步骤](OPERATIONS.md#使用-appctl-部署)

### Qdrant 加入 Appnet Pod

下面假定 `app-pod` 已通过 Appnet 接网，固定 IPv4 为 `10.201.55.2`。把示例保存为 `qdrant/compose.yml`，在项目目录准备 `storage/` 和 `compose.env`，填写实际的 `QDRANT_VERSION` 和 `QDRANT_API_KEY`。

```yaml
# x-appctl-pod 由 appctl 读取。其余服务配置直接写在 services 下。
x-appctl-pod: app-pod

services:
  qdrant:
    image: "docker.io/qdrant/qdrant:${QDRANT_VERSION:?Set QDRANT_VERSION}"
    pull_policy: never
    ports:
      - "6333:6333"
      - "6334:6334"
    environment:
      QDRANT__SERVICE__API_KEY: "${QDRANT_API_KEY:?Set QDRANT_API_KEY}"
    volumes:
      - "./storage:/qdrant/storage"
```

其他主机访问的是 **部署宿主机 IP** 的 TCP `6333` 和 `6334`。Appnet 从 `app-pod` 的登记查到 `10.201.55.2`，用它作为 DNAT 目标。Compose 的 `ports:` 中无需填写该 Pod IP。若访问仅发生在同一 Pod 内，可省略 `ports:`，通过共享的回环地址访问服务。

## 绑定挂载和卷

- 推荐用 `./目录:/容器目录` 或 `/绝对路径:/容器路径:ro`，也可用长格式 `type: bind`、`source:`、`target:`。Podlet 以 Compose 文件所在目录解析相对宿主机路径。部署前创建源文件或目录，确认部署账号能访问，容器进程也有需要的读写权限。为避免与命名卷混淆，相对绑定源写成 `./data` 这类显式路径。
- 普通文件用内容哈希检测变更，数据目录中的文件变化不会触发递归检查。命名卷可以在服务间共享，生命周期由项目管理。删除服务默认保留命名卷和绑定挂载中的数据。已部署的命名卷和网络定义变更需要单独迁移。
- 已包含 Unix socket 修复的 appctl 可以绑定挂载 socket。以 Gitea Runner 为例，部署账号先运行 `systemctl --user start podman.socket`，再用 `test -S "$XDG_RUNTIME_DIR/podman/podman.sock"` 确认 socket 已存在。可在 `compose.env` 中把 `PODMAN_SOCKET` 设为实际的绝对路径，并在 Runner 服务的挂载列表中使用 `"${PODMAN_SOCKET:?Set PODMAN_SOCKET}:/var/run/docker.sock"`。挂载该 socket 会授予容器通过 Podman API 操作该部署账号容器的权限。 [Podman API socket 文档](https://docs.podman.io/en/v5.4.2/markdown/podman-system-service.1.html)

## 变量替换

appctl 默认从 Compose 同目录的 `compose.env` 中读取替换值。每行写一个 `NAME=VALUE`，支持注释和带引号的值。可以通过 `--env-file /绝对路径/staging.env` 选用另一份文件，显式传入的相对路径以命令执行目录为基准。使用变量替换时应准备该文件，所用变量值取自选中的文件。

| 表达式 | 变量缺失或为空时的处理 |
| --- | --- |
| `${NAME}` | 缺失时报错，空值照用。 |
| `${NAME:-default}` | 缺失或为空时使用默认值。 |
| `${NAME-default}` | 仅缺失时使用默认值。 |
| `${NAME:?message}` | 缺失或为空时，报错并显示消息。 |
| `${NAME?message}` | 仅缺失时报错。 |
| `$${NAME}` | 保留字面量 `${NAME}` 传给下一阶段。 |

替换发生在 YAML 解析前，值会直接写入 YAML 文本。带引号、换行或特殊字符的值需符合所在位置的 YAML 写法。服务级 `env_file:` 将整份运行时环境文件传入容器。需要传入个别值时，可在 `environment:` 中显式引用。

## 部署前检查与回退

以下命令待在 Linux 部署服务器上由实际拥有容器和 Pod 的非 root 账号执行。先用 `inspect` 核对转换后的端口声明与挂载路径，再部署并查看实际状态。

```sh
appctl inspect qdrant
appctl deploy qdrant
appctl status qdrant --network
```

`inspect` 只展示 Compose 声明的端口和挂载，完整的网络、归属、来源路径和单元校验由 `deploy` 执行。Qdrant 示例部署成功后，网络视图应显示 `pod/app-pod`、固定 IPv4 及两条 DNAT 规则。若需要验证远端访问，从另一台允许访问的主机连接部署宿主机的端口。

| 报错 | 优先检查 |
| --- | --- |
| `Compose not found` | 核对项目目录和 `APPCTL_BASE_DIR`，文件名须为 `compose.yml` 或 `compose.yaml`。 |
| `Top-level Compose extensions require PyYAML` | 确认运行 appctl 的 Python 已安装 PyYAML。回退旧版 appctl 时，可先展开服务引用并移除对应的顶层通用扩展。 |
| `Explicit pull_policy: never required` | 每个服务是否都写了 `pull_policy: never`。 |
| `Appnet requires a fixed IPv4 port mapping` | 去掉映射中的具体 IP 前缀，使用固定端口和 TCP 或 UDP。去掉前缀前确认期望的访问范围。 |
| `Conflicting network settings` | 使用 Pod 或 Appnet bridge 时是否还声明了自定义网络、IP 或 DNS。 |
| `Missing config or bind source` | 绑定源是否存在。对于 Podman socket，核对部署账号的 UID、运行时目录和 `podman.socket`。较旧的 appctl 也可能拒绝已存在的 socket。 |
| `Compose variable ... is missing` | 实际读取的 `compose.env` 或 `--env-file` 是否包含变量。 |

普通配置变更回退时，恢复上一次部署的 Compose 文件、替换值和被修改的绑定配置，再以原部署账号重新执行 deploy。涉及 bridge、Pod 或持久卷的迁移按相应运维步骤处理。 [appctl 运维手册](OPERATIONS.md#使用-appctl-部署)
