# appctl

A lightweight, Compose-driven deployment and service management CLI for **rootless Podman, Quadlet, and systemd** on Linux.

Maintain a `compose.yml` or `compose.yaml` for each application, deploy only what has changed, and manage running services through a single command. appctl uses [Podlet](https://github.com/containers/podlet) to generate Quadlet definitions and delegates container lifecycle management to systemd instead of maintaining its own process supervisor.

Designed for self-hosted applications, single-server deployments, and CI/CD workflows where Kubernetes would add unnecessary complexity.

For installing and operating the Appnet networking tool with rootless Podman pods, see the [Appnet operations guide](OPERATIONS.md).

![Version](https://img.shields.io/badge/appctl-4.2-blue)
![Python](https://img.shields.io/badge/Python-3.9%2B-blue)
![Podman](https://img.shields.io/badge/Podman-5.4%20default-purple)

## Features

- **Compose as the deployment source** — generate `.container`, `.network`, and `.volume` files automatically with Podlet.
- **Incremental deployment** — compare image IDs, generated Quadlet definitions, referenced configuration files, and supported local drop-ins; restart only affected services.
- **Project-managed Quadlet drop-ins** — deploy service-specific systemd settings from directories next to `compose.yml`.
- **Local image caching** — reuse existing versioned images; explicitly refresh remote images with `--pull`.
- **Application lifecycle management** — start, stop, restart, and check the runtime state of a project or one service.
- **Compose resource inspection** — list published ports, exposed ports, volumes, and file mounts before deployment.
- **Ownership-aware cleanup** — remove services explicitly or through Compose changes. Explicit removal can also delete unused managed named volumes and networks.
- **Conflict detection** — check project ownership, unit names, and container/resource names before applying changes.
- **Deployment and operation history** — record structured JSON events, durations, outcomes, and image information, with automatic retention limits.
- **Concurrent operation protection** — serialize appctl operations for the deployment account using a file lock.
- **Operator-friendly output** — readable change reasons, status tables, summaries, error diagnostics, and optional verbose output; ANSI colors are disabled for non-interactive output.
- **Configurable deployment environment** — set the application root and Podlet compatibility target, and optionally check the invoking account.
- **Minimal dependencies** — a single Python script. PyYAML is needed if Podlet rejects top-level Compose extensions.

## How it works

```mermaid
flowchart TD
    A[compose.yml] --> B[appctl deploy]
    B --> C[Podlet: generate Quadlet files]
    C --> D[Validate ownership and configuration]
    D --> E[Resolve images and compare deployment state]
    E --> F{Changes required?}
    F -->|No| G[Keep existing services running]
    F -->|Yes| H[Preflight and install changed Quadlets]
    H --> I[Reload systemd and verify loaded units]
    I --> J[Stop removed services and update affected services in dependency order]
    J --> K[Verify all desired services, clean up old definitions, and save state]
    K --> L[Systemd manages rootless Podman containers]
```

Compose is used as a **configuration format**, not as the runtime orchestrator. appctl does not call `podman compose up` or `docker compose up`. Generated Quadlet definitions are managed by appctl; systemd manages the running services and their restart policies.

## Requirements

| Component | Requirement |
| --- | --- |
| Operating system | Linux with systemd user services (Debian 13 is the reference environment) |
| Python | 3.9 or later. Optional PyYAML for top-level Compose extensions |
| Podman | Rootless Podman with Quadlet support; 5.4 is the default compatibility target and reference version |
| Podlet | A release supporting Compose conversion, `--podman-version` for the chosen compatibility target, `--absolute-host-paths`, and the other flags used by appctl |
| Deployment account | The invoking non-root user, with rootless Podman and an active systemd user manager |
| Application directory | `$APPCTL_BASE_DIR/<app>/` (default: `/var/www/<app>/`). Use `compose.yml` or `compose.yaml`. If both exist, appctl uses `compose.yml`. |

The defaults are designed for the reference environment but can be overridden without modifying the script. Changing the Podlet compatibility target does not install or upgrade Podman, and does not guarantee compatibility with every Podman version. This is not a general-purpose Compose compatibility layer.

## Installation

Run `appctl.py` directly with Python 3.9 or later. Standard-library Python is sufficient for deployments that do not use the Compose extension fallback. On Debian, install `python3-yaml` to use top-level fields such as `x-runtime` with Podlet versions that reject them. Podman, Podlet, and systemd are separate Linux system requirements. [Compose extension examples](COMPOSE.md#compose-extensions-and-yaml-anchors)

### 1. Prepare rootless Podman

Install Python, Podman, and Podlet using the appropriate packages or release binaries for your distribution. On Debian, the core packages can be installed with:

```bash
sudo apt-get update
sudo apt-get install -y python3 podman uidmap
```

Install Podlet separately if necessary using its [release binaries](https://github.com/containers/podlet/releases).

Run appctl as a dedicated deployment user or an existing rootless Podman user. It uses the account associated with the invoking UID. The examples below use `www`. Configure the account's subordinate UID/GID ranges and rootless networking according to the [Podman rootless guide](https://github.com/containers/podman/blob/main/docs/tutorials/rootless_tutorial.md).

Enable lingering so its systemd user manager can run without an interactive login and start services after boot:

```bash
sudo loginctl enable-linger www
loginctl show-user www -p Linger
```

### 2. Install appctl

From the repository checkout, install `appctl.py` as a root-owned executable:

```bash
sudo install -o root -g root -m 0755 appctl.py /usr/local/bin/appctl
appctl --version
```

### 3. Verify the deployment environment

Run deployment commands in the deployment user's session. From an administrator account, the following example opens a shell with access to the `www` systemd user session, including when `www` has a non-login shell:

```bash
uid=$(id -u www)
sudo -u www -H env \
  XDG_RUNTIME_DIR="/run/user/$uid" \
  DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" \
  bash
```

In that shell:

```bash
id
podman info
podlet --version
systemctl --user list-units
```

For private registries, store the login credentials outside the application directory:

```bash
mkdir -p "$HOME/.config/containers"
chmod 700 "$HOME/.config/containers"
podman login --authfile "$HOME/.config/containers/auth.json" registry.example.com
chmod 600 "$HOME/.config/containers/auth.json"
```

Replace `registry.example.com` with your registry. appctl defaults to this auth file unless `REGISTRY_AUTH_FILE` is already set. Public images do not require a private registry login.

## Configuration

appctl reads these environment variables at invocation time. Unset variables use the defaults; empty or invalid values are rejected. No source-code edits are required.

| Variable | Default | Description |
| --- | --- | --- |
| `APPCTL_USER` | Current non-root account | Optional account check. When set, the name must match the invoking UID. |
| `APPCTL_BASE_DIR` | `/var/www` | Absolute path to the application root. Each project has a subdirectory containing its Compose file. |
| `APPCTL_PODMAN_VERSION` | `5.4` | Podlet's Quadlet compatibility target in `major.minor` form (for example, `5.4`). Select a target supported by your Podlet release and installed Podman. |

For example, to use an existing deployment account named `deploy` and an application root at `/opt/apps`, provision the directory as an administrator:

```bash
sudo install -d -o deploy -g "$(id -gn deploy)" -m 0750 /opt/apps/myapp
sudo loginctl enable-linger deploy
```

Run the following in the `deploy` account's shell with its rootless Podman environment and systemd user bus available (see Installation above):

```bash
export APPCTL_BASE_DIR=/opt/apps
export APPCTL_PODMAN_VERSION=5.4

# With /opt/apps/myapp/compose.yml in place:
appctl deploy myapp
appctl status myapp
```

For interactive Bash sessions, persist these exports in the deployment user's `~/.bashrc` (or your shell's equivalent). For CI/CD, scheduled jobs, or non-interactive SSH commands, explicitly set the variables in the job environment; do not assume interactive shell startup files will be loaded.

The settings are read from the process environment, not from the application's `.env` file or Compose file. Explicitly setting `APPCTL_USER=root` does not permit rootful execution. `--help` and `--version` remain available without a configured deployment account. Use `--verbose` to display the effective account, application root and compatibility target.

Keep these settings consistent for all operations on a deployment account. The application root changes where Compose is read; it does not relocate persistent bind mounts, installed Quadlets, registry authentication or state. Project names and resource ownership remain scoped to the deployment account's existing state and Quadlet directories, not to the application root. Changing the account or application root is not a migration mechanism. Do not reuse project names across unrelated application roots within the same account.

## Quick start

Deploy a small Nginx service using an external configuration file. This example is intended to be run locally and publishes only to the host loopback interface.

As an administrator, create the project directory:

```bash
sudo install -d -o www -g "$(id -gn www)" -m 0750 /var/www/demo
```

As `www`, create `/var/www/demo/compose.yml`:

```yaml
name: demo

services:
  demo-web:
    image: docker.io/library/nginx:1.28-alpine
    container_name: demo-web
    pull_policy: never
    restart: always
    stop_grace_period: 30s
    ports:
      - "127.0.0.1:18080:8080"
    volumes:
      - /var/www/demo/default.conf:/etc/nginx/conf.d/default.conf:ro
    logging:
      driver: journald
```

Create `/var/www/demo/default.conf`:

```nginx
server {
    listen 8080;
    location / {
        default_type text/plain;
        return 200 "Hello from appctl!\n";
    }
}
```

Deploy the project and verify it:

```bash
appctl deploy demo
appctl status demo
curl http://127.0.0.1:18080/
appctl logs demo -n 20
```

Modify `default.conf` and run `appctl deploy demo` again. appctl detects the file content change and restarts the affected service. If nothing has changed and the expected container is running, deployment is skipped.

The image tag above is illustrative. Use immutable release tags or digests in production, and publish a new tag whenever an image changes.

### Recommended project layout

```text
/var/www/
├── demo/
│   ├── compose.yml
│   └── default.conf
└── myapp/
    ├── compose.yml
    ├── .app.toml
    ├── .env
    └── data/
```

Application code and runtime dependencies belong in the container image. Host configuration and persistent data belong in the project directory. Bind-mount configuration files individually (preferably read-only) and data directories separately. Do not mount an empty host application directory over the image's application binaries.

For multi-service projects, define an explicit shared Compose network if services need to communicate by service name. An external reverse proxy can connect through explicitly published host ports; restrict those ports to trusted networks with host firewall rules.

## Commands

```text
appctl deploy APP [--pull] [--force] [--env-file FILE] [--pod NAME | --managed-pod NAME | --default-network] [--bridge NAME] [--ipv4 ADDRESS]
appctl start APP [SERVICE]
appctl stop APP [SERVICE]
appctl restart APP [SERVICE]
appctl remove APP [SERVICE] [--volumes] [--networks] [--pod]
appctl list [APP [SERVICE]]
appctl ps [APP [SERVICE]]
appctl status APP [SERVICE] [--view runtime|network]
appctl appnet-status [SERVICE | --project PROJECT]
appctl stats APP [SERVICE] [--no-stream] [--interval SECONDS | --processes]
appctl inspect APP [SERVICE] [--env-file FILE]
appctl logs APP [SERVICE] [-n N] [-f] [--since TIME] [--source journald|podman]
appctl history APP [--limit N]
appctl gc
appctl --help
appctl --version
```

| Command | Description |
| --- | --- |
| `deploy` | Read Compose, generate and validate Quadlets, resolve images, and apply incremental changes to the project. |
| `deploy --pull` | Check the registry even when an image is cached locally. Only restart services if other deployment conditions require it. |
| `deploy --force` | Start or restart every desired service, even if its deployment fingerprint is unchanged. |
| `deploy --pod NAME` | Join an existing rootless Podman pod. Overrides the Compose `x-appctl-pod` setting. |
| `deploy --managed-pod NAME` | Join an existing pod or create a project-owned Appnet pod when the name is absent. |
| `deploy --bridge NAME` | Use an Appnet bridge for registered standalone containers, or verify the bridge of the selected Appnet pod. |
| `start` | Start already-deployed services using installed Quadlet definitions. |
| `stop` | Temporarily stop already-deployed services without deleting deployment definitions or application data. |
| `restart` | Restart already-deployed services using installed definitions. |
| `remove` | Stop and uninstall deployed services. Keep named volumes and networks by default. |
| `list`, `ps` | List deployed services and their runtime states across all projects or for the selected project or service. |
| `status` | Show systemd and container state, images, deployment times, and uptime. |
| `status --network` | Show network attachments, addresses, bridge DNS and port mappings for the selected project or service. |
| `appnet-status` | Show Appnet networking status as JSON through sudo. |
| `stats` | Stream Podman resource usage or list individual processes for deployed containers. |
| `inspect` | Show ports and mounts declared in the current Compose file for a project or one service. |
| `logs` | Show or follow container output from a deployed project or one service, using journald or Podman. |
| `history` | List recent deployment and lifecycle operations (20 entries by default). |
| `gc` | Clean expired and excess history and old temporary state files across all projects. |

`APP` is the directory name under `APPCTL_BASE_DIR` (default: `/var/www`). For lifecycle and status commands, `SERVICE` selects a generated `.container` filename stem, normally the corresponding Compose service name. Omit it to operate on all managed container services in the project.

```bash
appctl deploy myapp
appctl deploy myapp --pull --force
appctl stop myapp myapp-api
appctl start myapp myapp-api
appctl restart myapp
appctl status myapp
appctl stats myapp --no-stream
appctl history myapp --limit 50
appctl gc
```

### Deploy into a Podman pod or Appnet bridge

```sh
appctl deploy myapp --pod backend
appctl deploy myapp --bridge br-app
appctl appnet-status
appctl appnet-status --project myapp
appctl appnet-status backend-network
```

Put `x-appctl-pod: backend` on its own line at the top level of `compose.yml` to apply the same pod to every service. A command-line Pod selection takes precedence over Compose. With neither a Compose Pod nor a command-line network selection, deploy reuses the saved external Pod or standalone bridge. On upgrade, appctl reads the prior selection from installed units. Use `--default-network` to leave an external Pod and return to the network defined by Compose or Podman. Remove a standalone Appnet unit before changing its network, and remove any obsolete Compose Pod directive before the next plain deploy.

The deployment account must own the selected pod. For an ordinary shared-network pod, configure port publishing on the pod itself. For an existing Appnet pod, the pod operator prepares the registered, attached infra container before appctl starts its members. Each member shares the pod's fixed IPv4 and has its own application listening ports.

```sh
appctl deploy myapp --managed-pod backend --bridge br-app
appctl status myapp
appctl remove myapp --pod
```

`--managed-pod` joins an existing Podman pod of the given name and records it as external. To create a missing Pod, supply `--bridge`. Appnet allocates a free IPv4 on that bridge unless you request a specific address with `--ipv4 ADDRESS`. appctl records the address returned by Appnet and uses it to verify the Pod on subsequent starts. A newly created Pod belongs to the project and its member units depend on a generated systemd user unit for the infra container. Later deployments reuse that selection. `status` displays the Pod and whether appctl created it. Use `remove APP --pod` to remove the project services and their project-created Pod. Pod creation and removal require explicit Appnet authorization. [Managed Pod setup](OPERATIONS.md#项目托管-pod)

For standalone Appnet containers, the administrator prepares the bridge and registers the container name, project and deployment UID using `appnet attach`. Both `attach --container-name` and `attach --pod-name` accept an optional `--ipv4`. Appnet saves the allocated or requested address at first registration. Later `attach SERVICE` calls reuse it. To move a standalone service to or from Appnet, remove the deployed unit first, prepare the registration if needed, and redeploy.

The systemd startup hooks use `appnet ip <registration>` to verify the live Pod or standalone container. For a Pod member they use `--member <container-name>` to verify its identity and shared IPv4. Calling `appctl start` on an already running Appnet service performs the network check before reporting it as unchanged. A failed check identifies the service and leaves repairs to the operator.

Deploy and remove check port ownership with `appnet dnat list` and submit the changes together with `appnet dnat apply`. appctl saves the batch before calling Appnet and records port ownership after a successful reply. Correct a rejected port in Compose and redeploy. If the reply was lost, retry the interrupted operation to replay the batch. Install the matching Appnet release and configure the shared sudo entry before upgrading appctl. [Appnet sudo setup](OPERATIONS.md#61-配置受限-sudo)

For either Appnet mode, appctl mounts the bridge's resolver file at `/etc/resolv.conf` read-only and turns Compose `ports` into Appnet DNAT mappings. Use fixed TCP or UDP mappings such as `"18080:80"` or `"15353:53/udp"`. Appnet publishes on physical IPv4 interfaces and supports local access through loopback. Omit Compose networks and DNS overrides for these deployments. Use `appnet-status` to check Appnet mappings and listeners. It forwards the JSON and exit status from Appnet, including partial reports.

See the Linux setup, sudo permissions, verification, and rollback steps. [Appnet deployment with appctl](OPERATIONS.md#使用-appctl-部署)

### Network status

```sh
appctl status myapp --network
appctl status myapp web --view network
```

For ordinary Podman containers and Pods, the view reads Podman network names or network mode, IPv4 addresses and published ports. For Appnet deployments it shows the registered endpoint, bridge, attachment state, observed and fixed IPv4, gateway, SNAT and resolver status. Members of a shared Pod show the Pod's attachment. The DNAT table lists each selected service's appctl-owned port claims, observed rules and target listeners.

Project-wide queries use `sudo -n appnet status --project APP` for project-owned endpoints. Selecting one service or using an external Appnet Pod queries `status REGISTRATION`. A partial Appnet query displays the available rows and returns exit code 1. A successful query may report a detached endpoint or a missing rule.

### List deployed services

```bash
appctl list                     # All projects
appctl ps myapp                 # One project
appctl ps myapp myapp-api       # One service
```

The table shows `SERVICE`, `STATUS`, `UPTIME`, and `PORTS`, sorted by project and service. A service name that already contains its project name is shown on its own. Other services use the `project/service` form.

`STATUS` combines systemd and container state. Common values include `up`, `down`, `failed`, `paused`, and `restart`. `missing` means the systemd unit was not found. `no-ctr` means systemd reports the service active while its container is absent. `run-only` means the container is running while the systemd unit is inactive.

`UPTIME` measures time since the current container started. `PORTS` includes live Podman bindings such as `local:5432` and `eth0:8443->443`. An entry such as `18080->80/tcp (Appnet)` is a port recorded in the project manifest and stays visible when the service stops. Use `status --network` for installed rules and target listeners, and `inspect` for ports declared in the current Compose file.

### Remove deployed services

```bash
appctl remove myapp myapp-api
appctl remove myapp myapp-api --volumes --networks
appctl remove myapp
appctl remove myapp --volumes --networks
```

`remove` stops the selected services, removes their container Quadlet definitions and deployment state, and reloads the systemd user manager. Omit `SERVICE` to remove every deployed service in the project. If a remaining service depends on the selected service, remove or update the dependent service first.

- `--volumes` deletes unused, project-owned named volumes and **permanently deletes their data**.
- `--networks` deletes unused, project-owned Podman networks.

With a service name, the options cover resources referenced by that service's installed definition. Resources shared with another deployed service in the project are kept, including when that service is stopped. Podman also protects resources still attached to other containers. Without a service name, the options cover the project's registered resources, including resources kept by earlier removals.

By default, named volumes and networks are kept. Bind-mounted files and directories, local images, Compose files, and operation history are preserved. Quadlet may clean up anonymous volumes when it removes a container. If the removed service is still declared in Compose, the next `deploy` recreates it. If removal is interrupted, retry the same command with the same options.

### Deployment time and uptime

`status`, `inspect`, `logs`, and `history` show the project's deployment time and uptime alongside the selected services' times. Deployment timestamps are in UTC. The project timestamp records the latest successful deployment that applied changes. Each service keeps its own last successful deployment time across lifecycle commands and no-op deploys.

Service uptime measures how long the current container has been running. Project uptime measures how long all deployed services have been running together, starting at the most recent container start. A dash indicates a stopped service or timing information that is unavailable. The `logs` command writes the timing summary to stderr and streams the container logs on stdout.

### Monitor resource usage and processes

```bash
appctl stats myapp                          # Live stats for the entire project
appctl stats myapp myapp-api --interval 2   # Live stats for one service
appctl stats myapp --no-stream              # Collect one sample
appctl stats myapp myapp-api --processes    # List individual processes
```

Resource statistics come from `podman stats` and include CPU, memory, block I/O, and PID counts. Podman refreshes every five seconds by default. Press Ctrl+C to stop the stream. Rootless statistics require cgroups v2, and the network I/O column may be unavailable.

`--processes` takes a snapshot with `podman top`. Each service's list contains the user, PID, parent PID, process state, CPU usage, elapsed time, and command. Both modes operate on running containers from the deployment manifest and report any selected services they skip.

### Inspect Compose ports and mounts

```bash
appctl inspect myapp              # All services in compose.yml
appctl inspect myapp myapp-api    # One service
```

`inspect` uses Podlet to read the current Compose file and works before the first deployment. The port table distinguishes host mappings declared with `ports` from container ports declared with `expose`. It also indicates host networking. The mount table shows the source, container path, and configured options for named volumes, anonymous volumes, bind-mounted files or directories, tmpfs, and mounted secrets.

The report reflects configuration declarations. Host ports assigned automatically by Podman and ports opened by the application at runtime depend on the running container. Use the same project and service names as with `deploy` and `status`.

### Substitute values from compose.env

Place `compose.env` next to the project's Compose file to manage values such as bind addresses and image tags in one place:

```dotenv
BIND_IP=127.0.0.1
IMAGE_TAG=1.4.0
```

```yaml
services:
  myapp:
    image: "registry.example.com/team/myapp:${IMAGE_TAG}"
    pull_policy: never
    ports:
      - "${BIND_IP}:8080:8080"
```

```bash
appctl deploy myapp
appctl inspect myapp --env-file ./staging.env
appctl deploy myapp --env-file ./staging.env
```

`--env-file` selects a replacement for the default file. Relative paths are resolved from the current working directory. When the default file is absent, appctl passes the original Compose file to Podlet. A missing explicitly selected file causes the command to fail.

Use one `NAME=VALUE` assignment per line. Blank lines, comments, and single- or double-quoted file values are supported. appctl substitutes values once as YAML source text before Podlet reads it, so choose values that fit their YAML context. Values come from the selected file.

| Expression | Behavior |
| --- | --- |
| `${NAME}` | Use the value and fail if the variable is unset. |
| `${NAME:-default}` | Use the default when the variable is unset or empty. |
| `${NAME-default}` | Use the default when the variable is unset. |
| `${NAME:?message}` | Show the message and fail when the variable is unset or empty. |
| `${NAME?message}` | Show the message and fail when the variable is unset. |
| `$${NAME}` | Preserve a literal `${NAME}`. |

Use Compose's service-level `env_file:` to pass an entire file of runtime environment variables into a container.

Run `deploy` after changing the file. If the resolved Quadlet changes, appctl updates the affected service. An edit to an unused variable leaves the deployment fingerprint unchanged.

### View container logs

```bash
appctl logs myapp
appctl logs myapp myapp-api -n 50
appctl logs myapp myapp-api -f
appctl logs myapp --since '1 hour ago'
```

By default, `logs` reads stdout and stderr recorded by Podman's `journald` log driver. It shows the latest 100 entries across the selected services in chronological order with their systemd unit names. The deployment account needs read access to the journals containing those entries.

The command uses the project's deployed service manifest. Journald entries remain available for a stopped or recreated container as long as the journal retains them. Both sources support `-f` to stream new entries and `-n 0 -f` to start with only new output. Press Ctrl+C to leave follow mode.

For a service using `k8s-file` or its `json-file` alias, choose `--source podman` to read through `podman logs`. This source can also read a project with mixed log drivers when the containers still exist. The line limit applies per container, and `--since` accepts Podman's time formats, including durations such as `1h` and RFC 3339 timestamps.

```bash
appctl logs myapp --source podman
appctl logs myapp myapp-api --source podman -f --since 1h
```

Podman needs the container and its retained logs to read file-based output. The command reports missing containers and services using the `none` driver while showing logs from the other available services. In follow mode, run the command again after a deployment replaces a container to follow the new container.

### Output options

Use `--verbose` (or `-v`) for child commands and detailed diagnostic output. Use `--no-color` or the `NO_COLOR` environment variable to disable ANSI colors. These flags may be placed before or after the subcommand.

```bash
appctl deploy myapp --verbose
NO_COLOR=1 appctl status myapp
```

Illustrative output for an unchanged project:

```text
appctl 4.2  |  DEPLOY  demo
----------------------------------------------------------------

[1/4] Generate & validate Quadlet
  OK      1 service(s), 0 resource definition(s) validated

[2/4] Resolve images & build deployment plan
  CACHE   library/nginx:1.28-alpine
  SKIP    demo-web.service
           unchanged
  INFO    0 to update, 1 unchanged, 0 to remove

----------------------------------------------------------------
NO CHANGES  |  0.23s  |  1 unchanged  |  1 cached
```

Exit codes: `0` indicates success or no changes, `1` an operation failure, `2` invalid CLI arguments, and `130` an operator interrupt. `status` reports runtime state; a stopped service alone does not make the status command fail.

## Deployment behavior

### Incremental updates

A service's deployment fingerprint includes:

- The generated Quadlet file content and resolved local image ID.
- SHA-256 hashes of regular files mounted using supported `Volume=` or bind `Mount=` definitions, and files referenced by `EnvironmentFile=`.
- The device and inode of bind-mounted Unix sockets. If Podman recreates its API socket, the next deploy detects the replacement and restarts services that mount it.
- Project-managed and supported local Quadlet and systemd drop-in files, including service-name prefixes under `$XDG_CONFIG_HOME/systemd/user` (default: `~/.config/systemd/user`).

Configuration file names are not restricted to `.app.toml` or `.env`. Files such as `.appprod.toml`, `settings.json`, and `config.yaml` are tracked when explicitly referenced. Missing required bind sources cause deployment to fail during preflight. Directory contents are deliberately not hashed recursively, so uploaded files, model files, and other persistent data do not trigger deployments.

Configuration changes are detected **when `appctl deploy` runs**; appctl is not a file watcher. For unchanged definitions, no `daemon-reload` is required merely because a mounted configuration file or image ID changed.

Use `pull_policy: never` explicitly in each Compose service. appctl resolves images before starting services and prevents implicit registry pulls during systemd startup. Prefer versioned image references; if a mutable tag has been updated, use `--pull` to refresh it.

Services can specify a Linux image platform in `linux/ARCH` form, such as `platform: linux/amd64`. appctl checks the cached image's platform and passes the same platform to `podman pull` when it needs to fetch the image.

When definitions change, appctl checks the candidate Quadlets with the Podman generator in a temporary directory. It verifies that systemd loads the expected units before stopping removed services. Updates follow the loaded systemd dependency order, and deployment success requires all desired services to be active with the expected images.

### Project-managed Quadlet drop-ins

Place each service's `<service>.container.d/` directory alongside `compose.yml`. Match the generated `.container` filename, which normally comes from the Compose service key. For example, service `mysql` uses `mysql.container.d/` even if Compose sets a different `container_name`.

```text
/var/www/gitea-server/
├── compose.yml
├── gitea.container.d/
│   └── 10-service.conf
└── mysql.container.d/
    └── 10-service.conf
```

```ini
[Service]
RestartSec=10
TimeoutStartSec=300
TimeoutStopSec=60
```

Run `appctl deploy gitea-server` to validate and install these `.conf` files under `$XDG_CONFIG_HOME/containers/systemd` (default: `~/.config/containers/systemd`). Use `[Unit]`, `[Service]`, and `[Install]` for systemd settings. Keep service identity, mounts, and commands in Compose. In a project drop-in, `[Container]` also supports `PodmanArgs=--memory=384m --memory-swap=384m` for container memory limits.

Adding, editing, or deleting a managed drop-in triggers a systemd user-manager reload and updates the affected service. Only files for generated container units are imported. When a deployed service is removed, appctl also removes its managed copies. Local drop-ins are kept. If one already occupies the same destination filename, move it aside before the first managed deploy.

### Lifecycle semantics

`start`, `stop`, and `restart` use installed Quadlet definitions, not pending edits to Compose. They do not regenerate Quadlets, pull images, or update the last successful deployment fingerprint. A recreated container can read the current content of mounted configuration files.

Stopping a service is temporary. systemd will not immediately restart a service explicitly stopped by the operator, but a subsequent deployment or system boot may start it again. Quadlet can remove the stopped runtime container object; this is normal and does not delete images, generated Quadlet definitions, or persistent data. systemd dependency relationships may affect other services.

### Resource ownership and removal

Generated Quadlets are installed in the deployment user's `$XDG_CONFIG_HOME/containers/systemd` (default: `~/.config/containers/systemd`). The project manifest records resource ownership and appctl checks for conflicts before mutating managed resources. Use unique service, container, volume, and network names across projects sharing a deployment account; Compose project names alone do not guarantee isolation in a shared Quadlet directory.

If a service is removed from Compose, appctl stops its owned systemd unit. It removes the old `.container` file after the desired services pass runtime verification and prunes its deployment state. A replacement can take over the old service's port after the old service stops. Networks, named volumes, their reserved definitions, local images, and host data remain. Changed network or volume definitions require manual migration. Keep at least one container service in Compose.

A renamed service can keep its `container_name` when the old service is removed from the same project's Compose file. During deployment, appctl verifies ownership, stops the old unit, and starts the new unit with that container name. Keep any data that should survive the rename in named volumes or host bind mounts.

The manifest also reserves named volumes referenced directly by containers, including volumes for which Podlet emits no `.volume` file. Services in the same project can share a named volume. Each named volume is reserved to one project per deployment account.

By design, appctl rejects unmanaged Quadlets or runtime objects with conflicting names and does not automatically adopt pre-existing services. Do not use another deployment tool concurrently against appctl-managed resources or directly edit generated definitions.

## State and operation history

```text
~/.local/state/appctl/         # or $XDG_STATE_HOME/appctl
├── deploy.lock
└── demo/
    ├── manifest.json          # owned resources, project drop-ins and deployment time
    ├── state.json             # last successful deployment state per service
    └── history/               # structured operation records
        └── <timestamp>-<id>.json
```

Deploy, start, stop, restart, and remove operations record successes, failures, and no-op results. Read-only operations such as `list`, `status`, and `history` do not create history entries. An interrupted operation may leave a `running` history entry. Records include event details and image identities where available; configuration values are not intentionally recorded. Keep credentials out of image references and review diagnostic output before sharing it.

History is automatically pruned on mutating operations across all projects. Defaults are **90 days and at most 100 records per project**. Change `DAYS` and `MAX_HISTORY` in the script to adjust retention. `appctl gc` also removes expired abandoned state-write temporary files. Current ownership manifests and active deployment state are not age-pruned.

Do not delete the manifest/state directory to clear history: these files are needed for safe ownership tracking and incremental deployment.

## CI/CD integration

Build and publish application images in your CI pipeline, then update the desired image reference in the server's Compose file. Run appctl as the deployment account with access to its systemd user manager:

```bash
appctl deploy myapp --no-color
```

If using non-default configuration, export the same `APPCTL_*` settings in the CI job environment before invoking the tool. A successful unchanged deployment exits with status `0`. The tool automatically acquires a per-account global lock, so multiple invocations cannot mutate its deployment state simultaneously. This lock does not protect Compose or configuration files from edits made by other programs; coordinate those writes with deployment jobs.

appctl is intentionally not a build system and does not implement remote orchestration. Registry authentication, SSH access, artifact publishing, and deployment authorization are handled outside the tool.

## Troubleshooting

```bash
appctl deploy myapp --verbose
systemctl --user status myapp-api.service
appctl logs myapp myapp-api -n 80
journalctl --user -u myapp-api.service -n 80 --no-pager
podman ps -a
```

For Quadlet generation issues, inspect the generated systemd unit and, on distributions with the standard generator path, use its dry-run mode:

```bash
systemctl --user cat myapp-api.service
/usr/lib/systemd/system-generators/podman-system-generator --user --dryrun
```

- **Wrong deployment account or path:** check `APPCTL_USER` and `APPCTL_BASE_DIR`. Run the command as the configured non-root account.
- **Unsupported conversion target:** check `APPCTL_PODMAN_VERSION`, `podman --version`, and `podlet --help`; use a target compatible with both tools.
- **User bus unavailable:** check the active user manager, `XDG_RUNTIME_DIR`, and lingering configuration.
- **Permission denied on a bind mount:** check rootless UID/GID mappings and file permissions. The container's numeric user is not necessarily the same as the host deployment user.
- **Name conflict:** check existing Quadlets, runtime resources, and the owning project's manifest. Do not delete unrelated resources to bypass a conflict.
- **Deployment failed partway through:** inspect logs and history, correct the problem, and run `deploy` again. Partial changes may already have been applied.

## Scope and limitations

appctl focuses on ordinary long-running, image-based services in a single rootless Podman environment. It currently does not provide:

- HTTP or application-level readiness checks, automatic rollback of running services, or blue/green deployments. appctl restores changed Quadlet files if live unit validation fails. Deployment verification checks systemd and the expected running container image.
- Multi-host scheduling, high availability, load balancing, or image building.
- Arbitrary Compose/Quadlet features, including pod creation, build/image units, oneshot/template units, custom aliases, dynamic resource specifiers, unrestricted `PodmanArgs`, or `GlobalArgs`.
- Recursive configuration-directory hashing, secret-value change tracking, comprehensive host-port conflict auditing, or full detection of external runtime changes.
- Automatic adoption of existing services, persistent enable/disable commands, or automatic image cleanup.

Use static, unique resource names, explicit bind paths and `pull_policy: never`. Keep identity, mount, and lifecycle settings in Compose instead of overriding them in local drop-ins. Validate changes on a non-production host before deploying. This is a trusted-operator tool, not a multi-tenant security boundary.

## Contributing

Run the regression suite with `python3 -m unittest discover -s tests`.

Bug reports, documentation improvements, reproducible compatibility reports, and pull requests are welcome. When reporting deployment issues, include the appctl, Podman, Podlet, and OS versions, a sanitized Compose example, and relevant `--verbose` output. Never include registry credentials, environment secrets, or private configuration contents.

## Related projects

- [Podman](https://podman.io/) — rootless container runtime.
- [Quadlet documentation](https://docs.podman.io/en/v5.4.2/markdown/podman-systemd.unit.5.html) — systemd integration for Podman.
- [Podlet](https://github.com/containers/podlet) — Compose-to-Quadlet conversion.
- [Compose Specification](https://compose-spec.github.io/compose-spec/spec.html) — the Compose configuration model.
