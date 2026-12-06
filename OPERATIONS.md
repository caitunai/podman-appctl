# Appnet 运维手册

本手册适用于 Linux、systemd 和 rootless Podman。命令按 Podman 5.4.2 编写，由管理员和部署用户在目标服务器上执行。Appnet 负责宿主机 bridge、容器接网、固定 IPv4、SNAT、DNAT 和 DNS。部署用户通过 Podman 和 systemd 用户服务管理容器的生命周期。

## 1. 部署方式和准备工作

推荐以应用为单位创建 Pod，把需要共享地址和生命周期的容器放在一起。Appnet 为一个 Pod 接入一对 veth。Podman 的 `--exit-policy=continue` 会在业务容器退出后保留 infra 容器。只要 infra 和共享网络命名空间还在，单个业务容器的启动或重启一般会沿用原 veth、固定 IP 和路由。整个 Pod、infra 或宿主机重启后，按运维流程重新接网。同一 Pod 的成员共用端口空间，分别监听各自的端口。 [Podman 5.4.2 Pod 创建与退出策略](https://docs.podman.io/en/v5.4.2/markdown/podman-pod-create.1.html)

| 项目 | 本手册示例 |
| --- | --- |
| 部署用户 | `www`。如果实际使用其他用户，替换后文的账户名和 sudoers 规则。 |
| 宿主机出口 | `eth0`，IPv4 `172.30.9.55` |
| 默认 bridge | `br-app`，子网 `10.201.55.0/24`，网关 `10.201.55.1` |
| 项目、服务、Pod | `appnet-demo`、`appnet-ops-demo`、`appnet-ops-demo` |
| Pod 地址和端口 | `10.201.55.30`，容器 TCP `8000`，宿主机发布 TCP `18030` |
| Appnet 二进制 | `/usr/local/bin/appnet`，由 root 所有 |

部署前按现场调整这些值。各服务器的 Appnet 子网应互不重叠，也应避开已有网卡地址和宿主机路由。确认示例 Pod 名、固定 IP 和发布端口未被占用。宿主机需要 `ip`、`ss`（iproute2）、`nft`（nftables）、`sysctl`、`nsenter`、`podman`、`sudo` 和 systemd。验收示例还使用 `curl`、`dig` 和 `jq`。部署用户须已能运行 rootless Podman，可用 `podman info` 检查。

由管理员启用部署用户的 linger。这样 systemd 用户管理器在开机时可启动服务，也会在用户退出登录后继续运行。 [loginctl 手册](https://www.freedesktop.org/software/systemd/man/latest/loginctl.html)

```sh
sudo loginctl enable-linger www
loginctl show-user www -p Linger -p RuntimePath
```

下文标明“部署用户”的命令在该账户的会话内执行。管理员也可在用户管理器启动后开启该用户的维护 shell。

```sh
www_uid=$(id -u www)
runtime_dir=/run/user/$www_uid
sudo -u www -H env XDG_RUNTIME_DIR="$runtime_dir" \
  DBUS_SESSION_BUS_ADDRESS="unix:path=$runtime_dir/bus" sh
```

## 2. 构建并安装 Appnet

在目标 Linux 服务器上取得要部署的 Appnet 源码版本，在仓库根目录以普通用户构建。最低 Go 版本以 `go.mod` 为准，目前为 Go 1.27.0。部署跨编译产物时，先确认服务器架构与产物一致。 [构建与交叉编译](APPNET.md#构建-linux-可执行文件)

```sh
git rev-parse --short HEAD
go version
go build -trimpath -o ./appnet .
sudo install -o root -g root -m 0755 ./appnet /usr/local/bin/appnet.new
sudo mv -f /usr/local/bin/appnet.new /usr/local/bin/appnet
/usr/local/bin/appnet --help
```

`--help` 应显示 `config`、`init`、`install`、`check`、`attach`、`detach`、`pod`、`ip`、`list`、`snat`、`dnat`、`remove` 和 `status`。更新已有安装前，按本手册的升级步骤备份当前二进制和配置。

## 3. 配置宿主机网络和开机恢复

### 3.1 首次生成和校验配置

由管理员执行以下命令。

```sh
ip -br -4 address
ip -4 route show table all
sudo env -u SUDO_UID /usr/local/bin/appnet config
sudoedit /etc/appnet/config.toml
sudo /usr/local/bin/appnet config validate
```

确认 `/etc/appnet/config.toml` 中 `[host]` 下的 `bridge`、`subnet`、`gateway`、`lan_interface` 和 `lan_address`。`bridge_group`、`veth_group`、`veth_prefix` 是宿主机级设置，通常使用默认值。首次 `config` 会同时生成 `/etc/appnet/resolv.conf`。如果随后手动改了网关，也要同步更新该解析文件里的 `nameserver`。已有配置时，可用 `config --new` 备份并生成独立样例，或用 `config --overwrite` 备份并替换生效文件。 [配置、备份和覆盖](APPNET.md#配置生成校验与备份)

### 3.2 安装系统服务

`install service` 创建 `/etc/systemd/system/appnet.service` 并打印后续命令。管理员自行加载和启用 unit。安装命令发现已有文件会保留它，升级时可先用 `systemctl cat appnet.service` 检查路径与依赖。

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet install service
sudo systemctl daemon-reload
sudo systemctl enable --now appnet.service
sudo systemctl status appnet.service --no-pager
sudo journalctl -u appnet.service -b --no-pager
sudo /usr/local/bin/appnet check
```

预期 `appnet.service` 为 `active (exited)`，`check` 输出 `Host network is ready`。开机时 unit 在 `network-online.target` 之后执行 `appnet init`，恢复已配置的 bridge、隔离、SNAT、已登记的 DNAT 及适用的 DNS 监听。本机的防火墙负责放行需要的转发与回程流量。修改防火墙时保留现有管理连接，从另一台服务器验证允许的入站流量。 [系统启动与防火墙](APPNET.md#宿主机网络)

### 3.3 检查 DNS

```sh
readlink -f /etc/resolv.conf
sudo ss -lntup 'sport = :53'
```

宿主机的 `/etc/resolv.conf` 指向 `/run/systemd/resolve/stub-resolv.conf` 时，`appnet init` 会管理 `/etc/systemd/resolved.conf.d/60-appnet-dns.conf`。此时 `10.201.55.1:53` 应同时有 UDP 和 TCP 监听，默认容器解析文件应指向 `10.201.55.1`。使用其他 DNS 架构的主机，由管理员将容器解析文件指向容器可达的 DNS 服务器。`127.0.0.53` 在容器内指向容器自身的回环地址。 [Appnet DNS 配置](APPNET.md#容器-dns)

### 3.4 可选的额外 bridge 与独立出口

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet config add-bridge br-backend \
  --subnet 10.201.57.0/24 --gateway 10.201.57.1
sudo env -u SUDO_UID /usr/local/bin/appnet init --bridge br-backend
sudo /usr/local/bin/appnet check --bridge br-backend
```

使用额外 bridge 时，Pod 成员挂载对应的 `/etc/appnet/resolv.br-backend.conf`，首次登记传入 `--bridge br-backend`，固定 IP 从该子网分配。若指定独立出口，在 `config add-bridge` 成对提供 `--lan-interface` 和 `--lan-address`，或编辑已有 `[[bridges]]`。Linux 根据宿主机路由选择出口后，Appnet 对指定出口做 SNAT。需要为该子网指定独立默认出口时，在宿主机持久化策略路由。 [独立出口与验证](APPNET.md#为-bridge-指定独立的-ipv4-出口)

## 4. 创建、接网和启动 rootless Pod

### 4.1 创建 Pod 并自动接网

管理员指定已初始化的 bridge 和部署 UID。Appnet 以该 UID 创建 rootless Pod，初始化 infra，接入 bridge 并登记同名服务。`--project` 省略时使用 Pod 名称。省略 `--ipv4` 时由 Appnet 从该 bridge 的子网分配地址。以下试点显式使用 `10.201.55.30`，便于与后续验收命令对照。

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet pod create appnet-ops-demo \
  --bridge br-app --ipv4 10.201.55.30 --project appnet-demo --owner-uid "$(id -u www)"
```

成功时 stdout 的 JSON 应包含 `attached: true`、`bridge`、`host_interface`、`pod_id` 和 `infra_container_id`。宿主机上的 `appnet-ops-demo.internal` 应解析到 `10.201.55.30`。创建失败时，Appnet 尝试按已验证的 ID 撤销本次创建并清理接网记录。如果 stderr 报告未能回滚，先以部署用户检查 Podman 中的同名 Pod，再用管理员身份检查 Appnet 登记。对已登记对象使用 `pod remove`，确认未登记的失败对象后由部署用户用 `podman pod rm` 清理。

#### 验证自动分配 IPv4

在目标 Linux 主机上，由管理员对已初始化的 `br-app` 运行以下命令。`appnet-auto-web` 须先由 `www` 以 `--network=none` 创建并完成 `podman init`。

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet attach appnet-auto-web \
  --project appnet-test --owner-uid "$(id -u www)" --container-name appnet-auto-web --bridge br-app
sudo env -u SUDO_UID /usr/local/bin/appnet pod create appnet-auto-pod \
  --bridge br-app --project appnet-test --owner-uid "$(id -u www)"
sudo env -u SUDO_UID /usr/local/bin/appnet list service
```

**待在 Linux 服务器验证。** 两次接网的 stdout 应返回同一子网内不同的 `ipv4`，服务清单应显示这两个地址已登记。对手工创建并初始化 infra 的 Pod，也可用 `attach --pod-name <Pod 名称>` 验证。停止试点并普通 `detach` 后，在服务清单中确认 `registered_ipv4` 保留。按原启动流程重新接网后应沿用原地址。验证完毕后，停止试点容器和 Pod，再由管理员通过 root 入口运行 `remove service appnet-auto-web` 和 `pod remove appnet-auto-pod` 清理并释放地址。

### 4.2 添加业务容器

以下命令由部署用户执行。`localhost/local/python:1` 须已在该用户的镜像存储中。先确认对应 bridge 的解析文件可读，再创建尚未启动的成员。示例只发布临时目录里的内容。

```sh
test -r /etc/appnet/resolv.conf
podman image exists localhost/local/python:1

podman create --pod appnet-ops-demo --name appnet-ops-demo-web --pull=never \
  --stop-signal SIGINT --tmpfs /srv/appnet-http \
  --volume /etc/appnet/resolv.conf:/etc/resolv.conf:ro \
  --entrypoint python3 localhost/local/python:1 \
  -m http.server 8000 --bind 0.0.0.0 --directory /srv/appnet-http
```

需要额外成员时，按相同方式执行 `podman create --pod appnet-ops-demo ...`，为每个服务分配独立的容器端口。Appnet 的对外映射在第 5 节通过 `dnat` 配置。

### 4.3 启动 Pod

确认第 4.1 节已接网，由部署用户执行 `podman pod start`，启动已创建并加入 Pod 的业务容器。

```sh
podman pod start appnet-ops-demo
podman ps --pod
```

以部署用户 `www` 按第 6.1 节配置授权后执行 `sudo /usr/local/bin/appnet status appnet-ops-demo`，预期 Pod 为 `running`、`attachment.state` 为 `attached`，`listeners` 中有 TCP `8000`。 [Podman Pod 启动](https://docs.podman.io/en/v5.4.2/markdown/podman-pod-start.1.html)

## 5. 发布端口与验收

部署用户 `www` 通过第 6.1 节的授权为自己的服务添加映射，并测试本机访问。

```sh
sudo /usr/local/bin/appnet dnat add appnet-ops-demo \
  --protocol tcp --host-port 18030 --container-port 8000
sudo /usr/local/bin/appnet snat >snat.json 2>snat.log
sudo /usr/local/bin/appnet dnat list >dnat.json 2>dnat.log
curl --fail --max-time 5 http://10.201.55.30:8000/
curl --fail --max-time 5 http://127.0.0.1:18030/
curl --fail --max-time 5 http://172.30.9.55:18030/
dig @10.201.55.1 appnet-ops-demo.internal A +short
```

启用了 Appnet 管理的 DNS 时，查询应得到 `10.201.55.30`。应用端口应绑定 Pod 的容器 IP 或 `0.0.0.0`。DNAT 默认在所有物理网卡接收流量，使用可重复的 `--exclude-interface <网卡>` 排除端口不应发布的入口。宿主机防火墙按现场允许相应来源与回程。

盘点时，`snat` 应显示 `br-app` 的出站规则，`dnat list` 应显示从 TCP `18030` 到 `10.201.55.30:8000` 的登记。两项的 `items[].state` 都应为 `installed`。 [NAT 列表输出](APPNET.md#nat-规则列表)

| 从哪里验证 | 预期结果 |
| --- | --- |
| 同一 Pod 内 | 用 `localhost:8000` 可以访问 HTTP 服务。 |
| 宿主机 | 固定 IP `10.201.55.30:8000`、`127.0.0.1:18030` 和未排除网卡的宿主机 IPv4 端口均可访问。 |
| 局域网对端主机 | 在防火墙放行时，可访问 `172.30.9.55:18030`。两端互发连接有需求时，各端分别测试。 |
| Pod 到局域网服务 | 从业务容器访问实际的 Redis、MySQL 或 HTTP 目标。目标端应看到相应 bridge 的 SNAT IPv4。 |
| 多 bridge | 直接访问其他 Appnet bridge 上的容器固定 IP 应失败。 |

### 批量更新 DNAT

**待在 Linux 试点宿主机验证。** 以下示例使用上节已运行并发布 TCP `18030 → 8000` 的 Pod。确认 TCP `18033` 和 `18034` 空闲后，由服务登记用户 `www` 使用第 6.1 节配置的 Appnet sudo 入口执行。

```sh
sudo -n /usr/local/bin/appnet dnat apply \
  --remove appnet-ops-demo:tcp:18030:8000 \
  --add appnet-ops-demo:tcp:18033:8000 \
  --add appnet-ops-demo:tcp:18034:8000
sudo /usr/local/bin/appnet dnat list
curl --fail --max-time 5 http://127.0.0.1:18033/
curl --fail --max-time 5 http://127.0.0.1:18034/
```

预期 stdout 返回 `{"version":1,"added":2,"updated":0,"removed":1}`，新 TCP 连接可访问 `18033` 和 `18034`，`18030` 从登记中撤回。重复原命令时，变更计数均为 `0`。再以 `appnet-ops-demo:tcp:18033:8001` 作为错误的 `--remove` 传入，并同时请求新增一条空闲端口。预期非零退出，已安装映射及新增请求涉及的端口均保持操作前状态。

当查询报告 `dnat_pending` 时，按 stderr 修复故障后重试原命令，或由管理员运行 `sudo env -u SUDO_UID /usr/local/bin/appnet init` 完成待处理批次。回滚用以下反向批次恢复原发布。回退 Appnet 二进制前先完成待处理批次。

```sh
sudo env -u SUDO_UID /usr/local/bin/appnet dnat apply \
  --remove appnet-ops-demo:tcp:18033:8000 \
  --remove appnet-ops-demo:tcp:18034:8000 \
  --add appnet-ops-demo:tcp:18030:8000
sudo /usr/local/bin/appnet dnat list
curl --fail --max-time 5 http://127.0.0.1:18030/
```

还可在目标 Linux 测试环境运行 `go test ./...`。使用 root 测试会覆盖要求文件归 root 所有的中断恢复用例，该用例使用临时目录和模拟 nftables 命令。

### 查询应用当前接网地址

在目标 Linux 宿主机上，管理员可查询任一已登记服务。部署用户通过受限 sudo 查询自己登记的服务。传入 Appnet 服务名，Pod 内可用 `--member` 指定运行中的业务容器。

```sh
sudo /usr/local/bin/appnet ip appnet-ops-demo
ip=$(sudo /usr/local/bin/appnet ip appnet-ops-demo --member appnet-ops-demo-web | jq -er '.ipv4') &&
  curl --fail --max-time 5 "http://${ip}:8000/"
```

**待在 Linux 服务器验证。** 运行中的试点 Pod 应输出 `ipv4: "10.201.55.30"`，其 `members` 应列出 `appnet-ops-demo-web` 并显示同一地址。停止单个业务容器后，Pod 仍保持接网时可查到 Pod IP，指定已停止成员应返回非零退出码。停止并 detach 整个试点后，查询应返回非零退出码且 stdout 为空；按原启动流程恢复后可再次查询。该命令为只读查询。

### 盘点本机资源

要在部署容器前验证网关 DNS，以获授权的部署账号运行 `sudo appnet list dns | jq '{complete, listeners, items}'`。如果 Appnet 的 resolved drop-in 声明了 `10.201.55.1`，应在 `listeners` 中看到该地址和端口 53。`tcp` 和 `udp` 均为 `true` 表示 systemd-resolved 确实在监听。首次部署前 `items` 可以为空。排查时用 `sudo ss -H -4 -lntup 'sport = :53'` 对照监听地址和进程。

在目标 Linux 主机上以试点服务的部署用户执行以下命令。管理员需要盘点所有用户时，在 root 会话中直接执行相同的 Appnet 子命令。每条命令在 stdout 输出一行 JSON，在 stderr 记录诊断。

```sh
sudo /usr/local/bin/appnet list pod
sudo /usr/local/bin/appnet list bridge
sudo /usr/local/bin/appnet list service
sudo /usr/local/bin/appnet list project
sudo /usr/local/bin/appnet list container
sudo /usr/local/bin/appnet list container --pod appnet-ops-demo
sudo /usr/local/bin/appnet list dns
sudo /usr/local/bin/appnet list veth
sudo /usr/local/bin/appnet list snat
```

**待在 Linux 服务器验证。** 试点运行时，`list pod` 和 `list service` 应显示 `appnet-ops-demo`、`ipv4: "10.201.55.30"` 和 `appnet-ops-demo.internal`，`list bridge` 应在 `br-app` 的地址中列出 `10.201.55.1` 并在 `domains` 中列出该服务域名，`list project` 应在 `appnet-demo` 项目下列出试点服务。停止并 detach 后，Pod 和服务清单应保留 `registered_ipv4`，接网 IP 应省略，bridge 下的服务域名应消失。按原启动流程可恢复试点接网。这些清单命令均为只读。 [清单字段](APPNET.md#资源清单)

试点运行时，`list container --pod appnet-ops-demo` 应列出 HTTP 成员及共享的 `10.201.55.30`。`list dns` 中 `appnet-ops-demo.internal` 应为 `present`，`list veth` 中试点应有一对状态为 `attached` 的接口，`list snat` 应显示对应 bridge 的出站规则为 `installed`。停止单个业务成员后，容器清单应保留成员及停止状态；停止整个 Pod 并 detach 后，DNS 记录应显示 `missing`，veth 清单中的对应记录应消失。

应用或监控调用 `status` 时可分别保存结果与日志。`complete: false` 表示查询不完整，命令仍会输出可取得的结果并返回非零退出码。DNAT 的 `installed` 和应用的 `target_listener` 是两个独立的状态。 [状态输出字段](APPNET.md#项目与服务状态)

```sh
sudo /usr/local/bin/appnet status --project appnet-demo >status.json 2>status.log
jq '{version, complete, bridges, services, dnat, issues}' status.json
```

## 6. 配置 Pod 开机启动和业务容器自动重启

下面是与 Appnet 命令配合的 systemd 用户服务示例。使用一个 unit 管理整组 Pod 的接网和启停，另一个 unit 监督业务容器。这样 HTTP 容器异常退出时，只重启该容器。以后增加重要成员时，可各设一个同样依赖 Pod unit 的业务 unit。部署时确认示例中的 `podman` 和 `sudo` 路径符合目标服务器。 [systemd 服务、停止清理与重启](https://www.freedesktop.org/software/systemd/man/latest/systemd.service.html) [Podman `start --attach`](https://docs.podman.io/en/v5.4.2/markdown/podman-start.1.html)

### 6.1 配置受限 sudo

管理员先安装带调用者权限检查的 Appnet，再通过 `sudo visudo -f /etc/sudoers.d/appnet` 为部署账号配置一个命令授权。二进制及其安装目录应由 root 控制。Appnet 根据 sudo 提供的 `SUDO_UID` 和资源归属授权操作。`NOPASSWD` 供 systemd 用户单元和 appctl 非交互调用，`NOSETENV` 和命令专用的环境默认值由 sudo 管理身份变量。 [sudoers 手册](https://github.com/sudo-project/sudo/blob/main/docs/sudoers.man.in)

```sudoers
Defaults!/usr/local/bin/appnet env_reset, env_keep="TERM", env_check="TERM"
www ALL=(root) NOPASSWD: NOSETENV: /usr/local/bin/appnet
```

部署用户直接用 `sudo -n /usr/local/bin/appnet …` 操作自己登记的服务。要委托该用户创建 Pod 或移除专用 bridge，管理员在目标 bridge 的 `[host]` 或 `[[bridges]]` 段设置该用户的 `owner_uid`。移除 bridge 时还会校验所有登记和运行时记录的归属。配置写入、初始化、安装系统 unit 和首次手工 `attach` 使用管理员 root 入口。候选配置文件用 `appnet config validate ./candidate.toml` 以当前用户身份校验。

例如，执行 `sudo appnet init --bridge br-app` 时，若 stderr 提示需要管理员入口，有完整 sudo 权限的管理员可执行 `sudo env -u SUDO_UID /usr/local/bin/appnet init --bridge br-app`。只获 Appnet 授权的部署账号应将该操作交给管理员。

**待在 Linux 服务器验证。** 管理员先运行 `sudo visudo -c`。以仅获 Appnet sudo 权限的 `www` 执行 `sudo -n /usr/local/bin/appnet status --project appnet-demo` 和 `sudo -n /usr/local/bin/appnet ip appnet-ops-demo`，预期可查询自己的服务。再尝试 `sudo -n /usr/local/bin/appnet init`、`sudo -n /usr/local/bin/appnet config validate ./candidate.toml` 及对其他 UID 服务的 IP 查询，预期退出非零。运行 `sudo -n SUDO_UID=0 /usr/local/bin/appnet status` 时，预期 sudo 拒绝覆盖身份变量。若需回退，先通过 `visudo` 撤销整条 Appnet 授权并恢复旧版的精确规则，再替换回旧版二进制。

### 6.2 安装部署用户的启动脚本和 unit

部署用户执行 `mkdir -p "$HOME/.local/bin" "$HOME/.config/systemd/user"`。将以下脚本保存为 `~/.local/bin/appnet-ops-demo-pod`，然后执行 `chmod 0755 "$HOME/.local/bin/appnet-ops-demo-pod"`。

```sh
#!/bin/sh
set -eu

pod=appnet-ops-demo
appnet=/usr/local/bin/appnet

case "${1:-}" in
  start)
    attempts=0
    until /usr/bin/systemctl --system is-active --quiet appnet.service; do
      attempts=$((attempts + 1))
      if [ "$attempts" -ge 60 ]; then
        printf '%s\n' '等待 appnet.service 就绪超时' >&2
        exit 1
      fi
      sleep 2
    done
    infra=$(/usr/bin/podman pod inspect --format '{{.InfraContainerID}}' "$pod")
    state=$(/usr/bin/podman container inspect --format '{{.State.Status}}' "$infra")
    if [ "$state" != initialized ]; then
      /usr/bin/podman init "$infra"
    fi
    /usr/bin/sudo -n "$appnet" attach "$pod"
    /usr/bin/podman pod start "$pod"
    ;;
  cleanup)
    if [ "${SERVICE_RESULT:-success}" != success ]; then
      /usr/bin/podman pod stop --ignore --time 10 "$pod"
    fi
    /usr/bin/sudo -n "$appnet" detach "$pod"
    ;;
  *)
    printf '%s\n' '用法：appnet-ops-demo-pod start|cleanup' >&2
    exit 2
    ;;
esac
```

保存为 `~/.config/systemd/user/appnet-ops-demo-pod.service`。

```ini
[Unit]
Description=Attach and start the Appnet demo Pod

[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=150s
TimeoutStopSec=45s
ExecStart=%h/.local/bin/appnet-ops-demo-pod start
ExecStop=/usr/bin/podman pod stop --ignore --time 10 appnet-ops-demo
ExecStopPost=%h/.local/bin/appnet-ops-demo-pod cleanup
```

保存为 `~/.config/systemd/user/appnet-ops-demo-web.service`。

```ini
[Unit]
Description=Supervise the Appnet demo HTTP container
Requires=appnet-ops-demo-pod.service
After=appnet-ops-demo-pod.service
PartOf=appnet-ops-demo-pod.service
StartLimitIntervalSec=60s
StartLimitBurst=5

[Service]
Type=simple
ExecStart=/usr/bin/podman start --attach appnet-ops-demo-web
ExecStop=/usr/bin/podman stop --ignore --time 10 appnet-ops-demo-web
Restart=on-failure
RestartSec=5s
TimeoutStopSec=30s

[Install]
WantedBy=default.target
```

`podman start --attach` 可附加到第一个 unit 已启动的容器，并将进程退出通知给 systemd。维护时通过用户 unit 启停业务。若整组 Pod 已经由第 4 节手动启动，先在部署用户会话里停组并清理接网，再交给 unit。

```sh
podman pod stop --time 10 appnet-ops-demo
sudo -n /usr/local/bin/appnet detach appnet-ops-demo

systemctl --user daemon-reload
systemctl --user enable --now appnet-ops-demo-web.service
systemctl --user status appnet-ops-demo-pod.service appnet-ops-demo-web.service --no-pager
journalctl --user -u appnet-ops-demo-pod.service -u appnet-ops-demo-web.service -b --no-pager
```

首次开机测试前，检查上述两个 unit 都已启动并通过第 5 节验收。若启动出现依赖失败，先查看系统 `appnet.service` 和 Pod unit 的 journal，修复原因后执行 `systemctl --user restart appnet-ops-demo-web.service`。Pod unit 的 `active (exited)` 表示接网和启动流程已完成，Pod 的实时状态通过 `appnet status` 查询。 [使用 appctl 管理业务成员](#使用-appctl-部署)

## 7. 重启、排查和恢复

### 验证业务容器、整组 Pod 和宿主机重启

| 场景 | 操作与预期 |
| --- | --- |
| 只重启一个已纳管的业务容器 | 部署用户执行 `systemctl --user restart appnet-ops-demo-web.service`。重启前后比较 infra 的 PID 和 `status` 中的 `host_interface`，并重新访问 DNAT 端口。若要验证 `Restart=on-failure`，让测试应用自行以非零状态退出，再查看该业务 unit 的 journal。 |
| 重启整组 Pod | 部署用户执行 `systemctl --user restart appnet-ops-demo-pod.service`。Pod 重新初始化和接网，成员随依赖启动。固定 IP、DNS 名称和发布端口应恢复，veth 名可能变化。 |
| 未配置用户 unit 时手工重启整组 | 部署用户先 `podman pod stop appnet-ops-demo`，再通过受限入口执行 `sudo -n /usr/local/bin/appnet detach appnet-ops-demo`。然后执行 `podman init <infra-id>`、`sudo -n /usr/local/bin/appnet attach appnet-ops-demo` 和 `podman pod start appnet-ops-demo`。管理员也可用 `sudo env -u SUDO_UID` 的 root 入口执行对应 Appnet 命令。 |
| 重启宿主机 | 计划重启后先看 `journalctl -u appnet.service -b`，再检查用户 unit 和 `appnet status`。在无人登录的情况下从对端主机确认发布端口可访问，并从 Pod 验证出站及 DNS。 |

### 更换单个业务容器的镜像

保持 Pod unit 运行。部署用户停止该业务成员的 unit，删除旧容器对象，再按第 4.2 节使用新镜像和原容器名执行 `podman create --pod appnet-ops-demo`。先保留原镜像标签和部署参数，数据库等持久数据使用部署定义中的挂载。

```sh
systemctl --user stop appnet-ops-demo-web.service
podman rm appnet-ops-demo-web
# 按第 4.2 节创建新容器，保留原容器名、端口和挂载。
systemctl --user start appnet-ops-demo-web.service
```

发布端口指向 Pod 的固定 IP，应用继续监听原容器端口即可沿用映射。升级失败时用原镜像和部署参数重建该成员，再验证 HTTP 和 DNS。

### 常见故障

| 现象 | 排查 |
| --- | --- |
| `service is not registered` | 首次接网须由管理员传入 `--project`、`--owner-uid` 和 `--pod-name` 或 `--container-name`。可用 `--bridge` 选择网桥，省略 `--ipv4` 时自动分配。 |
| `no free Appnet IPv4 addresses` | 用 `appnet list service` 核对目标 bridge 上已登记的地址。确认退役的服务已永久下线并删除登记，或选择另一座有可用地址的 Appnet bridge。 |
| `attach` 报容器已运行 | 先停止 Pod，检查 infra 和成员状态。按初始化、接网、启动的顺序执行。 |
| `running` 但 `attachment.state` 为 `detached` 或 `stale` | 检查是否通过 Podman 直接启动了整组 Pod。按整组恢复流程重新接网，并核对服务 UID、网桥和固定 IP。 |
| 固定 IP 可访问，宿主机端口不可访问 | 查 `status` 中的 DNAT `state`、`target_listener` 和 `route_localnet`，再核对宿主防火墙与 `nft list table ip appnet_dnat`。DNAT 发布端口可以没有宿主机监听套接字。 |
| Pod 访问局域网或外网失败 | 确认 `check` 通过、`net.ipv4.ip_forward` 为 `1`，核对宿主机实际出口、SNAT 规则计数和回程。多网卡时可用 `ip -4 route get <目标IPv4> from <Pod固定IP> iif <bridge>` 检查选路。 |
| IP 可通，域名失败 | 检查 Pod 内 `/etc/resolv.conf`、网关 TCP/UDP 53 和宿主机 `/etc/hosts`。使用 systemd-resolved 时核对 `status` 的 `bridges[].dns`。 |

宿主机防火墙全量执行 `flush ruleset` 会移除 Appnet 的规则。按设计文档安排隔离和回环保护，再运行 `sudo systemctl restart appnet.service` 恢复并验证。 [防火墙重载流程](APPNET.md#宿主机网络)

## 8. 升级、停用和下线

### 升级与回滚

在计划维护窗口内，由管理员备份当前二进制、`/etc/appnet/` 和 `/var/lib/appnet/`。如果有额外 bridge，备份应包含各自的解析文件。如果变更了用户 unit 或 sudoers，保留相应版本。

```sh
backup_dir=$(sudo mktemp -d /var/backups/appnet.XXXXXXXX)
sudo cp -a /usr/local/bin/appnet "$backup_dir/appnet"
sudo cp -a /etc/appnet "$backup_dir/config"
sudo cp -a /var/lib/appnet "$backup_dir/registry"
printf 'Backup directory: %s\n' "$backup_dir"

sudo install -o root -g root -m 0755 ./appnet /usr/local/bin/appnet.new
sudo env -u SUDO_UID /usr/local/bin/appnet.new config --new
```

修改并用新版的 `config validate <候选文件>` 校验候选配置。按需替换生效配置，涉及子网、网关、bridge 或固定 IP 的变更时先停止相关 Pod，按网络迁移处理。确认后原子替换二进制并复测一个 Pod。

```sh
sudo mv -f /usr/local/bin/appnet.new /usr/local/bin/appnet
sudo /usr/local/bin/appnet config validate
sudo systemctl restart appnet.service
sudo /usr/local/bin/appnet check
sudo env -u SUDO_UID /usr/local/bin/appnet status appnet-ops-demo
```

回滚时停用受影响的用户 unit。如果要回到采用逐条 sudo 授权的旧版，先按第 6.1 节恢复旧规则。随后在同目录用临时文件原子换回相互匹配的二进制、配置和解析文件，重新校验 TOML，再启动 Appnet 系统服务和 Pod 用户服务。只有在确认可以覆盖备份后产生的登记及映射变更时，才恢复 `/var/lib/appnet/` 的备份。恢复后用 `status`、DNS 查询和对端请求验收。

### 临时停用与永久下线

| 目的 | 操作 |
| --- | --- |
| 暂停整个 Pod | 部署用户执行 `systemctl --user stop appnet-ops-demo-pod.service`。停止流程调用普通 `detach`，清理 veth 和 Appnet hosts 记录，保留固定 IP 登记及 DNAT。用 `systemctl --user start appnet-ops-demo-web.service` 恢复。 |
| 撤回一个发布端口 | 服务的登记用户执行 `sudo /usr/local/bin/appnet dnat remove --protocol tcp --host-port 18030`。 |
| 永久删除 Pod 服务 | 部署用户先执行 `systemctl --user disable --now appnet-ops-demo-web.service` 并停止 Pod unit，再以登记用户执行 `sudo /usr/local/bin/appnet pod remove appnet-ops-demo`。管理员也可使用 `sudo env -u SUDO_UID` 入口。最后清理该服务的用户 unit。 |
| 永久删除 bridge | 先停用使用该 bridge 的所有部署 unit。已登记为 bridge 所有者并获得 sudo 授权的用户可执行 `sudo /usr/local/bin/appnet remove bridge br-backend`。共享 bridge 或含其他用户服务的 bridge 由管理员使用 `sudo env -u SUDO_UID` 入口删除。命令会删除目标 bridge 上的登记服务，并清理对应 NAT、hosts、容器解析文件和 systemd-resolved 监听。 |

**待在 Linux 服务器验证。** 在试点 Pod 运行时，管理员执行 `sudo env -u SUDO_UID /usr/local/bin/appnet pod remove appnet-ops-demo`，预期非零退出，stderr 列出 `appnet-ops-demo-web` 及状态，原端口和域名继续可用。停止试点 Pod 和相关 unit 后重试，预期 stdout 返回 `registration_absent: true`。以部署用户检查 `podman pod ps`，以管理员检查 `appnet status`、`appnet dnat list`、宿主机 hosts 和先前记录的 veth，确认该 Pod 及对应资源已清理。若需要恢复，按第 4 节重新创建 Pod 和业务成员，再按第 5 节恢复端口映射；提前保留原部署参数和持久数据。

整机停用 Appnet 时，先永久下线相关服务和各座 bridge，再运行 `sudo systemctl disable --now appnet.service`。确认不再使用后，可移除 `/etc/systemd/system/appnet.service` 和 `/usr/local/bin/appnet`，执行 `sudo systemctl daemon-reload`，并按运维留存要求保存配置备份。卸载后如需恢复，重新安装二进制和系统服务，使用 `remove bridge` 打印的配置及解析文件备份，再从应用部署源重建已删除的 Pod 和端口映射。 [永久下线与恢复](APPNET.md#永久下线与验证)

## 使用 appctl 部署

本节适用于试点 Linux 服务器上的 systemd、rootless Podman 5.4.2 和 Podlet。管理员按第 2、3 节安装并初始化 Appnet，并将新版 `appctl.py` 安装为 root 所有、部署用户可执行的 `/usr/local/bin/appctl`。以下以 `www` 为部署用户。先确认试点的固定 IPv4、服务名和发布端口空闲。使用额外 bridge 时，由管理员运行 `appnet config add-bridge` 和 `appnet init --bridge <名称>`。

appctl 默认使用当前非 root 账号。其他账号可在自己的 systemd 用户会话中运行；例如项目位于 `~/apps/myapp/compose.yml` 时，先执行 `export APPCTL_BASE_DIR="$HOME/apps"`，再执行 `appctl deploy myapp`。需要在自动化脚本中核对身份时可设置 `APPCTL_USER`。使用 Appnet 时，管理员按第 6.1 节授权实际部署账号，Pod、服务登记及托管 Pod 创建所需的 bridge 归属均按该账号的 UID 核对。

### 加入已有 Pod

部署用户执行 `appctl deploy myapp --pod backend`，或把 `x-appctl-pod: backend` 写在项目 `compose.yml` 顶层后执行 `appctl deploy myapp`。命令行选择优先。普通 Pod 的宿主机映射由创建 Pod 时的发布参数定义。

已有 Appnet Pod 须先按第 4 节完成登记和接网，由 Pod 所有者保持 infra 网络就绪。每个 appctl 管理的成员独占其应用监听端口，使用同一个 Pod 固定 IPv4，并挂载所在 bridge 的解析文件。已有同名业务容器或同名业务 unit 时，先卸下旧业务启动定义并移除旧业务容器，保留数据和 Pod。若已有手工 DNAT 需要移交，管理员先撤回旧映射，再由 appctl 部署对应的 Compose `ports`。

开机托管时，将 Pod 的第 6 节用户 unit 配为业务成员的依赖。例如在项目的 `web.container.d/10-pod.conf` 中写入以下内容，单元名换成实际的 Pod unit。

```ini
[Unit]
Requires=appnet-ops-demo-pod.service
After=appnet-ops-demo-pod.service
PartOf=appnet-ops-demo-pod.service
```

业务成员启动前通过 `appnet ip <Pod 登记名>` 检查 Pod 接网。启动后用 `--member <Podman 容器名>` 核对同一 Pod ID、实际成员 ID 和共享 IPv4。Pod unit 负责整组网络。管理员安排系统 `appnet.service` 在启动相应用户管理器之前完成，必要时为系统的 `user@<UID>.service` 配置 `Requires=appnet.service` 和 `After=appnet.service`。

### 项目托管 Pod

以部署用户执行下列命令。Pod 名称在该用户的 Podman 中已经存在时，appctl 直接将 Compose 容器加入该 Pod。缺少 Pod 时，通过 `--bridge` 指定管理员已初始化的 bridge，由 Appnet 分配空闲 IPv4。需要指定地址时可追加 `--ipv4 10.201.55.30`。

```sh
appctl deploy myapp --managed-pod backend --bridge br-app
appctl status myapp
```

Appctl 用 `sudo -n appnet pod create` 以部署 UID 创建 Pod 并接网。管理员把目标 bridge 的 `owner_uid` 配成该部署 UID，并按第 6.1 节授权 Appnet 二进制。appctl 将创建结果中的 Pod ID 和实际 IPv4 写入项目记录。后续 `appctl deploy myapp` 复用记录。成员的用户单元依赖 `appctl-myapp-pod.service`，由它在需要时初始化、接网并启动 infra。整机启动的依赖顺序仍按上节配置。已登记 Pod 的 Podman 对象缺失时，先由管理员核对并清理原登记，再重试部署。

在 Linux 试点宿主机上待验证。以部署用户执行上例，确认 `appctl status myapp --network` 显示 `br-app`，实际 IPv4 与固定 IPv4 均等于 `sudo -n /usr/local/bin/appnet ip backend` 返回的地址。再次运行 `appctl deploy myapp`，预期沿用原 Pod ID 和 IPv4。重启一个成员，预期地址和 infra ID 沿用。再选择一个已存在的 Pod 部署试点成员，确认状态显示 `existing` 且 Pod ID 沿用。

回滚时以部署用户运行 `appctl remove myapp` 撤回业务单元及其端口。要同时回收 appctl 创建的 Pod，使用 `appctl remove myapp --pod`。Appctl 会检查 Pod ID、Appnet 登记、现存容器以及其他项目的依赖，再撤回 Pod 登记。要回退 appctl 版本，在仍使用新版 appctl 时先撤除本节创建的项目单元，再恢复上一版并重新部署。

### 查看项目网络

在 Linux 试点宿主机上，以部署用户执行。以下步骤待验证。

```sh
appctl status myapp --network
appctl status myapp web --view network
```

普通 Podman 网络读取部署账号可见的容器或 Pod infra 信息。Appnet 项目、成员和外部 Pod 查询都使用第 6.1 节的同一条 sudo 授权。按登记名查询外部 Pod 时，该 Pod 须登记在调用者的 UID 下。

预期共享 Pod 的各成员显示相同的 bridge 和固定 IPv4。对已接网的 Pod，核对实际 IPv4、bridge 的 DNS 和解析文件路径。已发布端口的成员会列出其 DNAT 规则与目标监听状态。选择单个成员时应只看到该成员的端口。对普通 Podman 服务，核对网络名称和宿主机发布端口。若 Appnet 查询不完整，预期仍显示可取得的行并返回退出码 1。网络视图为只读操作，切回运行状态用 `appctl status myapp`。

### 独立容器首次登记

本例项目为 `appnet-web`，其 Compose 服务 `web` 声明 `container_name: appnet-web`、已缓存的镜像 `docker.io/library/nginx:1.28`、`pull_policy: never` 和 `ports: ["18031:80"]`。省略 Compose `networks` 和 DNS 覆盖。现有 Appnet 登记可直接跳过首次登记步骤。

部署用户在该名称尚未部署时创建并初始化临时容器。Compose 使用的固定容器名要与登记一致。

```sh
podman create --network=none --name appnet-web docker.io/library/nginx:1.28
podman init appnet-web
```

管理员用实际部署 UID 登记。省略 `--ipv4` 时，从所选 bridge 自动分配并在成功结果的 `ipv4` 字段返回固定地址。手工初始化的 Pod 可将 `--container-name` 换成 `--pod-name`，使用同样的分配方式。首次登记参数由管理员提供。

```sh
www_uid=$(id -u www)
sudo env -u SUDO_UID /usr/local/bin/appnet attach appnet-web \
  --project appnet-web --owner-uid "$www_uid" --container-name appnet-web \
  --bridge br-app
```

部署用户移除这个已初始化的临时容器，管理员随后撤回临时接网。固定 IP 登记供 appctl 创建的正式容器复用。

```sh
# 部署用户
podman rm --force appnet-web
# 管理员
sudo env -u SUDO_UID /usr/local/bin/appnet detach appnet-web
```

完成下一节的 sudo 授权后，由部署用户执行 `appctl deploy appnet-web --bridge br-app`。后续 `appctl deploy appnet-web` 复用已记录的 bridge。使用外部 Pod 的项目也会记住 Pod 名称及已发现的 Appnet 登记名。首次部署缺少独立容器登记时，appctl 打印供管理员执行的首次 attach 命令，其中包含项目、部署 UID、容器和 bridge。临时停止保留固定 IP 及发布端口，下次启动会恢复 veth 和域名。

### 日常 sudo 授权

管理员先安装带调用者权限检查的 Appnet，再按第 6.1 节配置部署账号的免密授权。升级 appctl 可执行文件前先完成这两步。已安装的 systemd 单元会在启动时调用新版 appctl。

首次发现外部 Pod 时，appctl 从 `status` 按部署 UID 和 Podman 名称查找登记。记录登记名后，后续部署使用 `status <登记名>`，支持同一部署 UID 的跨项目共享 Pod。接网、逐成员查询和批量端口更新都使用同一个 sudo 入口。

多端口部署会将撤回和发布合并为一次调用。首次提交收到 Appnet 明确拒绝回执后，部署用户可修正 Compose 并重新部署。回执丢失时，重试原 deploy 或 remove，appctl 会先重放已保存的批次。重放遇到拒绝时，appctl 会核对端口登记；若发现早先尝试可能已经发布了新的目标，会保留记录，供排查后继续重试。若提示其他项目留下未完成批次，先恢复对应项目，或请管理员按本手册的 DNAT 恢复步骤处理。

以部署用户身份复用已有 Pod 时，显式传入的 bridge 或 IPv4 必须与实际接网相符。托管 Pod 的 infra 仍在运行但接网异常时，deploy 会在重启成员前退出。先用 `appctl status <项目> --network` 和 `sudo -n /usr/local/bin/appnet ip <Pod 登记名>` 核对故障；需要重新接网时，在维护窗口停止该 Pod 的所有业务成员，停止经核对的 infra 容器，再部署项目。若其他项目共享此 Pod，随后启动这些项目的成员。

### 待验证与回滚

在 Linux 试点项目中，以部署账号将新增的宿主机端口设为 `80`，预期 deploy 在启动服务前报错。改为可用的高位端口后重新部署，核对 `appctl status <项目> --network` 的规则和监听。对已存在的 Appnet Pod 传入另一座 bridge，预期 deploy 在加入业务成员前报错。

回退这次更新时，先完成未确认的 DNAT 批次。在维护窗口备份项目清单和用户 unit，停止受影响的独立容器 unit，再由管理员恢复配套的旧版 appctl 和 appnet。部署账号使用旧版 appctl 按原 bridge 重新 deploy，以重新生成匹配的启停钩子。

以下项目待在 Linux 试点机验证。部署用户分别对已部署的独立容器和外部 Pod 项目执行不带网络参数的 deploy，预期沿用原 bridge 或 Pod，外部 Pod 的所有权继续归原所有者。对运行中的服务执行 `appctl start <项目> <服务>`，预期已接网服务跳过重启，接网检查失败时返回非零并指出服务名。核对 `list` 中标有 Appnet 的登记端口、`status --network` 中的实际规则与监听，以及 `inspect` 中的 Compose 声明。使用同一宿主机端口更换目标端口时，核对一次批量替换后的规则和实际访问结果。回退前先用当前版本完成所有未确认批次，恢复匹配的 appctl 与 sudoers，并在旧版 deploy 时显式传回原 Pod 或 bridge。

在试点 Linux 服务器上，由部署用户执行以下命令。Python 测试使用仓库源码和模拟的宿主机命令。

```sh
python3 -m unittest discover -s tests
appctl deploy appnet-web --bridge br-app
appctl appnet-status --project appnet-web
sudo -n /usr/local/bin/appnet ip appnet-web
podman exec appnet-web cat /etc/resolv.conf
curl --fail http://127.0.0.1:18031/
appctl restart appnet-web web
appctl appnet-status appnet-web
curl --fail http://127.0.0.1:18031/
```

预期容器解析文件指向对应 bridge 的 DNS，`ip` 返回当前容器 ID、`br-app` 和登记的 IPv4，状态报告显示容器 `attached`、DNAT `installed`，HTTP 可访问。另从允许的对端发出同样的请求，并在容器内查询实际业务域名。测试 Pod 时，重新运行原部署命令以更新已安装的单元，然后查询 `sudo -n /usr/local/bin/appnet ip <Pod 登记名> --member <Podman 容器名>`。重启一个成员后，预期成员 ID 更新，Pod 的 infra ID、veth 和固定 IPv4 沿用原值。调整或删除一条 Compose `ports` 后重新部署，确认旧映射撤回，其他成员的映射继续可用。开启用户开机托管的部署还需在计划重启后重复验证。

仅回滚本次 appctl 更新时，先以部署用户停止受影响的项目服务，再由管理员恢复上一版 appctl 可执行文件及其查询授权。随后以部署用户执行原部署命令，按原有 Pod 或 bridge 参数重新生成旧版单元，并重复 DNS 和端口检查。

撤回 Appnet 部署时，先以部署用户执行 `appctl remove <项目> [服务]` 撤回对应映射和业务单元，再按需恢复原 Compose、镜像版本和启动定义。要永久释放独立容器的固定 IP，管理员确认映射已撤回后执行 `sudo env -u SUDO_UID /usr/local/bin/appnet detach appnet-web --remove`。Pod 的共享登记在整组下线时按第 8 节处理。
