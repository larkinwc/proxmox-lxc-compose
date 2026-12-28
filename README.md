# proxmox-lxc-compose

Run Compose-style services as native Proxmox LXC containers.

## Installation

On the Proxmox node, run as root:

```bash
curl -fsSL https://raw.githubusercontent.com/larkinwc/proxmox-lxc-compose/main/install.sh | sh
lxc-compose version
```

The installer checks the release archive against its SHA-256 checksum and
installs to `/usr/local/bin`. No Go toolchain is required. It needs `curl`
or `wget`, `tar`, `install`, and `sha256sum` or `shasum`.

<details>
<summary>Pin a version, install manually, or build from source</summary>

### Pin a version or change the destination

```bash
curl -fsSL https://raw.githubusercontent.com/larkinwc/proxmox-lxc-compose/main/install.sh \
  | VERSION=v1.1.0 INSTALL_DIR="$HOME/bin" sh
```

### Manual download

Download the archive for your platform from
[Releases](https://github.com/larkinwc/proxmox-lxc-compose/releases).
For Linux x86-64:

```bash
tar -xzf lxc-compose_Linux_x86_64.tar.gz
sudo install -m 0755 lxc-compose /usr/local/bin/
```

### From source

With Go 1.23+, install the latest tag or build the development version:

```bash
go install github.com/larkinwc/proxmox-lxc-compose/cmd/lxc-compose@latest

# Or build the current branch with version metadata:
git clone https://github.com/larkinwc/proxmox-lxc-compose.git
cd proxmox-lxc-compose
sudo make install
```

</details>

## Docker Compose to LXC in 30 seconds

![Animated terminal comparing Docker Compose and lxc-compose: validate, start nginx, inspect the guest, test nginx and stop the service](assets/compose-demo.gif)

This illustrated walkthrough shows the development CLI. The installer follows
the latest release, which may not include every command shown. Unlike Docker
Compose, `lxc-compose down` stops guests without removing them.

## Project Overview
`lxc-compose` reads a Compose-style YAML file and uses it to create, start,
stop, and inspect **Proxmox** LXC containers via the `pct` CLI. Services map to
auto-allocated VMIDs, and OCI images are converted to LXC templates on demand.

## Features

- **Docker-compose style YAML** describing one or more LXC services.
- **`config` and `doctor`** for offline validation and live node checks.
- **Project-scoped services** with `exec` by service name and a `ps` table
  showing live addresses, CPU, memory and disk usage.
- **`up` / `start` / `stop` / `restart` / `down` / `pause` / `unpause`** driven
  through the Proxmox `pct` CLI.
- **Cluster-wide VMID allocation** with a persisted service→VMID mapping and
  a read-only `up --dry-run` preview.
- **OCI image support**: any `image:` that isn't a Proxmox template volid is
  auto-converted to an LXC template on `up` (cached, refreshable). Image process
  defaults can be overridden per service without changing the shared image cache.
  Template services also support command, entrypoint, and environment overrides.
- **Resource / storage / network translation**: CPU, memory, rootfs, extra
  mounts, and bridged networking (DHCP or static) map to `pct` options.
- **OCI registry helpers** (`images pull/push/list/remove`) with local caching,
  and a standalone `convert` command.

> **Scope note.** This tool targets **Proxmox** LXC (via `pct`), so it must run
> on a Proxmox node for live operations. Familiar CLI syntax does **not** mean
> full Docker Compose compatibility. Unsupported settings fail validation; see
> [Compose → Proxmox field mapping](#compose--proxmox-field-mapping) and
> [Limitations](#limitations).

## Prerequisites

- A Proxmox VE node for `doctor`, lifecycle, `pull`, `logs`, `ps` and `exec`. Run
  these on the node as root. `config` works offline on a development machine.
- Docker or Podman for OCI conversion and registry operations. Native Proxmox
  templates need neither.
- Go 1.23 or later only when building from source, not for binary installation

## Proxmox Integration

This tool manages **Proxmox** LXC containers, not upstream LXC. Container
lifecycle operations are executed through a pluggable backend; the default
backend shells out to the Proxmox `pct` CLI (a REST API backend can be added
behind the same `proxmox.Backend` interface).

### Choose a Compose file

Use `-f FILE` before or after a project command, or set `COMPOSE_FILE`.
The flag takes precedence. Only one file is supported; files are not merged.
Without either, the nearest directory containing a matching file wins,
starting in the current directory and walking up to the filesystem root.
Within each directory, precedence is `lxc-compose.yml`, `lxc-compose.yaml`,
`compose.yaml`, `compose.yml`, `docker-compose.yaml`, then `docker-compose.yml`.
Compose filenames support a subset of standard Compose syntax, including
`.env` interpolation, `env_file`, environment lists and maps, `mem_limit`,
whole-core `cpus`, and named volumes. Keep Proxmox-specific options under
`x-proxmox` when sharing files with Docker Compose. The legacy
`lxc-compose.yml` and `lxc-compose.yaml` names preserve literal dollar signs.
Port publishing and Docker bridge networking are not implemented.

### Validate before deploying

```bash
lxc-compose -f stack.yml config          # offline; lists validated services
lxc-compose config -f stack.yml -q web   # errors only; useful in CI
lxc-compose doctor -f stack.yml          # on the target Proxmox node
lxc-compose up -f stack.yml --dry-run
```

`config` checks a single YAML document and rejects duplicate or unknown keys.
It validates the selected services' images, resource sizes, mount targets,
network settings and runtime overrides. `config`, `pull` and `up` (including
`--dry-run`) reject unsupported settings before fetching images or contacting
Proxmox. For offline validation, no VMID state, registry or template is
needed. The optional `version` field is accepted.

`doctor` checks dependencies, cluster inventory and quorum, local storage
availability and content types, active bridges and template readability.
For OCI services it checks the selected engine. With no default compose file
it checks node defaults instead; an explicitly supplied file must exist.
`FAIL` results give a nonzero exit status. `WARN` results are advisory.
Neither command creates containers or downloads images.

### Projects and upgrades

The default project name combines the compose file's directory name with a
short hash of its absolute path. Two files can both define `web` without
sharing a VMID, even in the same directory. Use the same `-f` on subsequent
commands, or choose a stable project name from the beginning with
`-p NAME` (`--project-name`). The flag overrides `LXC_COMPOSE_PROJECT_NAME`,
which overrides `COMPOSE_PROJECT_NAME`, then the path default.
Moving a file changes its default project;
use the original project name from `ps --all` with `-p` to keep managing it.

```bash
lxc-compose up -p staging -f stack.yml
lxc-compose ps -p staging
lxc-compose exec -p staging web nginx -t
lxc-compose down -p staging -f stack.yml
```

**Upgrading from a global mapping:** `-p legacy` selects the original
`~/.lxc-compose/vmids.json` and its deployment records in place. Use it for
all commands managing those guests. A matching legacy service blocks an
implicit new deployment to prevent accidental duplication. To intentionally
create a separate copy, give it a different explicit project name. No existing
mappings are moved or adopted automatically.

### Everyday commands

```bash
lxc-compose -p staging up -d
lxc-compose -p staging stop web
lxc-compose -p staging start web
lxc-compose -p staging restart -t 30 web
lxc-compose -p staging pull web
```

`up` always runs detached; `-d` makes that explicit. `start`, `stop` and
`restart` operate on existing guests without applying configuration changes.
Omit service names to select all services in the file. Starting an already
running guest or stopping a stopped one does nothing. Restart starts a stopped
guest. Unpause frozen guests first. `stop`, `restart` and `down` allow
`-t/--timeout SECONDS` (default 10) before Proxmox can force a stop.

**`down` stops only.** `down --rm` destroys containers and disposable disks
but retains named volumes. `pull` refreshes the shared LXC template
cache once per distinct selected OCI image, skipping native templates. It
does not change existing guests or their VMIDs. `restart` will not deploy a
new image; review `up --dry-run --recreate SERVICE` and back up data first.

### Start dependencies and wait for readiness

```yaml
services:
  web:
    image: nginx:alpine
    depends_on:
      db: {condition: service_healthy}
    healthcheck:
      test: ["CMD", "nginx", "-t"]
      interval: 2s
      retries: 5
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:?set POSTGRES_PASSWORD}
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres"]
      interval: 2s
      timeout: 3s
      start_period: 10s
      retries: 10
```

`lxc-compose up -d --wait --wait-timeout 120 web` starts `db` first.
`depends_on: [db]` waits for a running guest; `service_healthy` requires
a successful guest probe before the dependent starts, even without `--wait`.
`--wait` also checks the final selection. The shared timeout starts after
template preparation. Probe failure returns an error without tearing down
started guests. Checks run during `up`, not as a background monitor.
`--recreate web` does not replace dependencies unless explicitly selected.

Add `--discover` to populate a managed block in each selected guest's
`/etc/hosts` using current guest IPs. Run it for the whole project to refresh
all names after address changes. This is a snapshot, not DNS: guests need
working networking, a shell and awk. Entries are written after startup, so
applications should retry initial connections. Host networking is unchanged.

### Inspect and run commands

```bash
lxc-compose ps                    # current project, including stopped guests
lxc-compose ps -p staging web     # filter by project and service
lxc-compose ps --all              # all local guests, including unmanaged ones
lxc-compose exec web -- id
lxc-compose exec web sh -c 'id && hostname'
printf 'hello\n' | lxc-compose exec web cat
```

`ps` shows live IP addresses, CPU percentage and used/limit memory and disk.
A dash indicates missing data or an unmanaged project. Measurements come
from the node; `ps` does not execute anything in the guest.

Put `exec` flags before the service name. Arguments after it are passed
directly to `pct exec`, without shell expansion or forwarding the host
environment. Standard input, output, error and the process exit status are
passed through. Only a running local guest matching the project's service
mapping is eligible. `exec`, `pause`, `unpause` and `ps` need only the
project identity, not the contents of the compose file.

### Read service logs

```bash
lxc-compose logs --since 30m --timestamps db
lxc-compose -f stack.yml logs -f --tail 50 web
lxc-compose logs -f --log-file /var/log/nginx/access.log web
```

`logs` runs `journalctl` inside the project's running guests via `pct exec`.
Omit names to stream all services in the file, with service prefixes when
reading more than one. `--since` accepts a duration or RFC3339 timestamp.
For a guest without journald, use `--log-file` to read an absolute **guest**
path with `tail`; `--since` and `--timestamps` are journal-only. These sources
do not capture arbitrary OCI stdout/stderr. Use `--file` or put `-f FILE`
before `logs` to select a compose file: after `logs`, `-f` means follow.

### VMID mapping

Proxmox addresses containers by a numeric **VMID**, while compose files name
services. On `up`, new services get the lowest free VMID starting at 100.
`pvesh get /cluster/resources --type vm` accounts for LXC containers, QEMU
VMs and templates across all nodes, including stopped guests. `pct list` and
saved mappings also reserve IDs. If the cluster lookup fails, `up` stops
rather than guessing. Lifecycle commands still operate on local containers only.

The `name -> vmid` mapping is saved in
`~/.lxc-compose/projects/<project>/vmids.json`. Even missing guests retain
their reserved IDs across projects until `down --rm` clears them. If an ID
is now owned by a VM or a container on another node, `up` reports the owner
instead of remapping or replacing it. Check for migration before retrying.

### Preview changes

```bash
lxc-compose up --dry-run
lxc-compose up -f stack.yml --dry-run --recreate web
```

The preview lists each selected service, proposed VMID and action. It checks
local ownership, cluster inventory and configuration drift just like `up`.
For a replacement it warns about managed disk deletion and shows changed
field names when available, not environment values. It does not write state,
reserve IDs, pull images or check template availability. Another deployment
can claim an ID between preview and creation.

### Repeatable lifecycle and recreation

`up` records the successfully applied service configuration and effective node
defaults in `vmids.json.state.json` next to the project's mapping. Repeating it leaves a matching
running container unchanged, starts a matching stopped container, and leaves a
paused container paused. If the mapped container is missing, it is provisioned
again at the same VMID.

Changing a service or an effective node default requires explicit recreation:

```bash
lxc-compose up --recreate app
lxc-compose up --pull --recreate app
```

Recreation destroys the selected container, its rootfs and ordinary managed
mounts, then provisions its replacement at the same VMID. Named volumes
declared under `volumes` are retained. Back up data first.
Selected configurations and template availability are checked before stopping
existing containers; a hostname or VMID ownership mismatch is rejected.
Mappings created by older versions have no recorded desired configuration and
also require `--recreate`; they are never silently adopted. `down --rm` removes
both the mapping and desired-state record unless named volumes remain.

The Proxmox smoke covered legacy mapping refusal, repeated `up`, starting a
stopped container, refusing changed memory without recreation, explicit
replacement, refresh flag refusal, recovery of an externally removed container,
and teardown.

### Persistent named volumes

```yaml
services:
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:?set POSTGRES_PASSWORD}
      PGDATA: /var/lib/postgresql/data/pgdata
    volumes:
      - pgdata:/var/lib/postgresql/data
    x-proxmox:
      storage: {root: 2G}
volumes:
  pgdata:
    x-proxmox: {size: 8G, storage: local-lvm}
```

Use `compose.yaml` for this example. Set the password in the environment
before running `config` or `up`. Use a subdirectory for `PGDATA` so that
filesystem entries such as `lost+found` don't prevent initialization.

Each volume is a Proxmox-managed disk for one service, not a host directory.
An empty declaration (`pgdata: {}`) defaults to 8 GiB on the service's pool.
Run `up --dry-run` to see the allocation. During `up --recreate` or
`down --rm`, the tool stops the guest, verifies disk ownership and removes
the mount references under the Proxmox configuration lock before destruction.
It keeps the exact disk IDs and VMID in the project state. A subsequent `up`
on the same node reattaches them. No automatic resizing or transfer between
services or privilege modes is supported.

**Keep the project state and back up the data independently.** A removed
guest's VMID is reserved by this tool, not by Proxmox. Do not reuse the ID
or purge unreferenced disks. Detached volumes still consume storage. Do not
destroy the guest directly with `pct destroy` while the disks are attached.
Snapshots, pending changes and interrupted volume operations require manual
inspection rather than automatic deletion. The volume workflow uses the
node's Proxmox Perl modules in addition to `pct`.

### Node defaults

Some Proxmox concepts have no compose-file equivalent and are supplied via
environment variables:

| Variable             | Default     | Purpose                                            |
|----------------------|-------------|----------------------------------------------------|
| `PROXMOX_STORAGE`    | `local-lvm` | Storage ID for the container rootfs                |
| `PROXMOX_BRIDGE`     | `vmbr0`     | Default bridge for interfaces without one          |
| `PROXMOX_ROOTFS_GB`  | `8`         | Default rootfs size (GB) when `storage.root` unset |
| `PROXMOX_VMID_BASE`  | `100`       | Lowest VMID auto-allocation will assign            |

The template to provision from is taken directly from each service's
`image:` field (see [Auto-conversion via `up`](#auto-conversion-via-up)).

### Compose → Proxmox field mapping

These fields are translated to `pct` options on `up`:

| Compose field            | Proxmox (`pct`) option            |
|--------------------------|-----------------------------------|
| `image`                  | OS template (volid, or converted) |
| `cpu.cores`              | `--cores`                         |
| `cpu.shares`             | `--cpuunits`                      |
| `cpu.quota` / `period`   | `--cpulimit` (cores)              |
| `memory.limit`           | `--memory` (MB)                   |
| `memory.swap`            | `--swap` (MB)                     |
| `storage.pool`           | rootfs storage ID                 |
| `storage.root`           | rootfs size (GB, rounded up)      |
| `storage.mounts[]`       | `--mpN`                           |
| `network.interfaces[]` / legacy `network.*` | `--netN name=,bridge=,ip=,gw=` |
| `network.dns`            | `--nameserver`                    |
| `security.isolation` / `security.privileged` | `--unprivileged` (privileged → 0) |

If a service declares no network, it gets a DHCP `eth0` on the default bridge
(like docker-compose).

### Command, entrypoint, and environment

`command` and `entrypoint` are argument arrays; no implicit shell is added.
For OCI images, omitted arrays inherit image defaults, while `[]` explicitly
clears that array. An explicit `entrypoint` also clears the image's default
command unless `command` is supplied. Image environment and working directory
are retained.

Environment precedence is **image → `env` → `environment`**. An empty value
overrides the image value; an empty map does not clear inherited variables.
Values are quoted literally, including spaces, quotes, shell metacharacters,
and newlines.

```yaml
services:
  web:
    image: nginx:alpine
    command: ["nginx", "-g", "daemon off;"]
    environment:
      NGINX_ENTRYPOINT_QUIET_LOGS: "1"
```

For native templates, a command/entrypoint override replaces distro init as
PID 1. With environment-only overrides, the wrapper still executes `/sbin/init`.
Systemd-based templates also receive a `DefaultEnvironment` drop-in so the
variables reach actual system services; inspecting `/proc/1/environ` is not a
reliable check because systemd sanitizes its own environment.

Overrides produce separate content-addressed templates; the original template
and shared OCI image archive are not modified. Cached archives and JSON metadata
contain environment values and are owner-only. Generated guest runtime files
are also owner-only. Existing metadata-less caches are rebuilt rather than
guessing an init command. Template derivation uses `tar`, plus `xz` or `zstd`
for those source compression formats.

The wrapper brings up loopback and the configured interface names, and honors
static addresses/gateways. It requests DHCP only for DHCP interfaces; without
network configuration, it uses DHCP `eth0` on the default bridge.

Changing runtime overrides is configuration drift: use `up --recreate` to apply
them to an existing container, with the same disk-destruction warning described
above.


### Limitations

If upgrading from v1.1.0, run `config` before deploying. Settings that
would previously have been ignored now block deployment, including:

- Docker-style bind mounts (use `storage.mounts`), `storage.backend`, `storage.auto_mount`,
  mount `type` and mount options other than `ro` or `readonly`.
- `ports`, `network.port_forwards`, `devices`, bandwidth settings, network
  hostname overrides, and legacy interface fields shadowed by `interfaces`.
- `security.apparmor_profile`, `selinux_context`, `seccomp_profile`, and
  individual Linux `capabilities`.

Other notes:

- Live guest operations must run on the Proxmox node (the `pct` backend is local-only).
- Real-node behavior is covered by integration tests gated behind the
  `integration` build tag and `PROXMOX_INTEGRATION=1` (see below).
- `pause` / `unpause` freeze and thaw guest processes in memory using
  `lxc-freeze` / `lxc-unfreeze`; they do not use CRIU or save checkpoints.
  `ps` inspects `lxc-info` to distinguish frozen guests from running ones.
  These LXC utilities must be available on the Proxmox node.

## Configuration

Configuration can be provided via:
- Configuration file (default: ~/.lxc-compose.yaml)
- Environment variables
- Command line flags

### Global Flags

- `--config`: Config file path (default: ~/.lxc-compose.yaml)
- `--debug`: Enable debug logging
- `--dev`: Enable development mode

### Image Cache Configuration
The tool includes an intelligent caching system for OCI images:

- Default cache location: ~/.lxc-compose/images
- Default TTL: 24 hours
- Automatic cleanup of expired images
- Cache can be configured via:
  - `LXC_COMPOSE_CACHE_TTL`: Cache TTL in seconds (default: 86400)
  - `LXC_COMPOSE_CACHE_DIR`: Custom cache directory path

## Usage

```bash
# Validate, check the target node and preview before starting containers
lxc-compose config
lxc-compose doctor
lxc-compose up --dry-run
lxc-compose up -d

# Stop containers without removing them
lxc-compose down

# View container status
lxc-compose ps

# Follow a service journal
lxc-compose logs -f web

# Refresh OCI images and explicitly replace existing containers
lxc-compose up --pull --recreate

# OCI image registry helpers
lxc-compose images pull [registry/repository:tag]
lxc-compose images list

# Convert an OCI image to an LXC template (standalone)
lxc-compose convert [image] -o templates/out.tar.gz

# Manage templates
lxc-compose template create [container] [template] -d "description"
lxc-compose template ls
lxc-compose template apply [template] [new_container]
lxc-compose template rm [template]
```

### Converting OCI Images to LXC Templates

```bash
lxc-compose convert nginx:alpine -o templates/nginx.tar.gz
```

`convert`, automatic conversion on `up`, and registry operations select the
first engine available on `PATH`: Docker, then Podman. Set
`LXC_COMPOSE_OCI_ENGINE` to `docker` or `podman` to require one, or `auto`
for the default. A failed command does not switch engines. Podman conversion
resolves short names like `nginx:alpine` to `docker.io/library/nginx:alpine`
without an interactive registry prompt. Use a fully qualified name for other registries.

```bash
LXC_COMPOSE_OCI_ENGINE=podman lxc-compose convert nginx:alpine -o templates/nginx.tar.gz
LXC_COMPOSE_OCI_ENGINE=podman lxc-compose up
```

Conversion pulls the image, flattens its filesystem, applies the
OCI→LXC compatibility fixes described below, and writes a gzip-compressed
LXC template that Proxmox (`pct` / `pveam`) can provision from.

#### What the converter does

OCI images and LXC containers differ in several ways that prevent a raw
filesystem export from working as an LXC template. The converter
bridges these gaps automatically:

1. **Real gzip output.** Both engines export an *uncompressed* tar.
   Proxmox expects a compressed archive, so the converter repacks the
   rootfs as a genuine `.tar.gz` (the output name is normalized to end in
   `.tar.gz`).
2. **Log symlinks.** Many images symlink `/var/log/.../*.log` to
   `/dev/stdout` and `/dev/stderr`. In an *unprivileged* LXC container
   those targets aren't writable the way they are under Docker, which
   makes daemons like nginx abort with "Permission denied". The converter
   replaces these symlinks with regular files.
3. **Entrypoint / command.** An OCI image's `CMD`/`ENTRYPOINT` is
   metadata, not a service, so a normal LXC init never starts it. The
   converter captures the image's entrypoint+command via `image inspect`
   and generates a small init wrapper
   (`/usr/local/bin/lxc-compose-init.sh`) that reproduces it under LXC.
4. **Networking.** Docker configures networking externally. The wrapper
   waits for `eth0` to be plumbed into the container's network namespace,
   brings the link up, and runs a DHCP client before exec'ing the image
   command. A `/etc/network/interfaces` file is also written as a
   documented fallback for images booted with their own init.

#### Auto-conversion via `up`

`lxc-compose up` resolves each service's `image:` automatically — no flags
or env vars required:

- An image that is already a **Proxmox template volid** (it contains a
  `:vztmpl/` segment, e.g. `local:vztmpl/alpine-3.22.tar.xz`) is used as-is.
- Any other reference is treated as an **OCI image**, converted, imported
  into the local template cache, and used to create the container. The
  captured entrypoint/command is applied via the container's
  `lxc.init.cmd`.

```yaml
services:
  web:
    image: nginx:alpine          # OCI image -> auto-converted
  base:
    image: local:vztmpl/alpine-3.22.tar.xz   # template volid; no derivation without overrides
```

```bash
lxc-compose up                  # converts nginx:alpine -> template -> running CT
```

Conversion is **cached**: an already-converted image is reused on
subsequent `up` runs. To refresh against an updated upstream image:

```bash
lxc-compose up --pull --recreate # existing containers require explicit recreation
```

Like docker-compose, every service receives a DHCP `eth0` on the default
bridge unless the compose file specifies its own network configuration.

> **Init mechanism & fallback.** The primary mechanism is the LXC init
> command (`lxc.init.cmd`) pointing at the generated wrapper. Because the
> wrapper becomes PID 1 (rather than a full init), `lxc-compose down`
> uses `pct shutdown --forceStop`. If the application does not shut down
> within the timeout, it is forcibly stopped. To use a real init, install the
> command as a normal service (e.g. an OpenRC/systemd unit) inside the
> image and omit the init wrapper.

> **Note:** conversion currently targets Alpine/Debian-family images.

### Configuration File (lxc-compose.yml)

Two runnable examples live in [`examples/`](examples/):

- [`examples/nginx-oci.yml`](examples/nginx-oci.yml) — run an OCI image
  (`nginx:alpine`) directly; `up` auto-converts and starts it. Validated
  end-to-end (DHCP IP → HTTP 200 → teardown).
- [`examples/alpine-template.yml`](examples/alpine-template.yml) — provision
  from an existing Proxmox template volid with static IP and an extra mount.

Minimal OCI service:

```yaml
version: "1.0"
services:
  web:
    image: nginx:alpine     # not a vztmpl volid -> auto-converted on `up`
    cpu:
      cores: 1
    memory:
      limit: 256M
    storage:
      root: 2G
    # No network block: gets a DHCP eth0 on the default bridge.
```

Provision from a template volid with static networking:

```yaml
version: "1.0"
services:
  app:
    image: local:vztmpl/alpine-3.19-default_20240207_amd64.tar.xz
    cpu:
      cores: 2
    memory:
      limit: 512M
      swap: 256M
    storage:
      pool: local-lvm
      root: 4G
    network:
      interfaces:
        - type: bridge
          bridge: vmbr0
          ip: 192.168.1.50/24
          gateway: 192.168.1.1
          dns: [1.1.1.1]
    security:
      isolation: strict     # -> unprivileged
```

> Only the fields in
> [Compose → Proxmox field mapping](#compose--proxmox-field-mapping) take
> effect. Unsupported settings block deployment (see [Limitations](#limitations)).

## Development

### Prerequisites

- Go 1.23 or higher (including the Go 1.23.0 toolchain)
- Access to Proxmox system
- Docker or Podman (for image conversion)

### Testing

Unit tests run anywhere (Proxmox commands are mocked):

```bash
make test
```

Integration tests exercise the real `pct` CLI and only run on a Proxmox node:

```bash
PROXMOX_INTEGRATION=1 \
  PROXMOX_TEST_TEMPLATE="local:vztmpl/alpine-3.19-default_20240207_amd64.tar.xz" \
  PROXMOX_TEST_STORAGE=local-lvm PROXMOX_TEST_VMID=999 \
  go test -tags integration ./pkg/proxmox/ -run Integration -v
```

To exercise native systemd service environment propagation, additionally set
`PROXMOX_TEST_SYSTEMD_TEMPLATE` to a Debian/systemd template volid. This test
refuses to replace an existing VMID and cleans up its derived template and guest.
`PROXMOX_TEST_VMID` must always identify a dedicated disposable guest.


### Binary releases

GoReleaser v2 builds static, CGO-free binaries for Linux and macOS
(amd64/arm64) and Windows (amd64). Archives contain `lxc-compose` (or
`lxc-compose.exe`), README, and LICENSE; `checksums.txt` lists SHA-256 hashes.
The binary's `version` command includes the release version, commit, and date.

Validate and build locally without publishing:

```bash
make release-check
make release-dry-run
```

Artifacts are written to `dist/`. CI also builds snapshot artifacts for pushes
and pull requests. The tag-triggered release workflow runs tests, then publishes
with the repository's built-in `GITHUB_TOKEN` (`contents: write`); no custom
`RELEASE_TOKEN` secret is required. Both workflows use the Go version in `go.mod`.

To publish, commit and push the desired changes, then push a new `v*` tag.
Check the [existing releases](https://github.com/larkinwc/proxmox-lxc-compose/releases)
first: the cutover release must be newer than v1.0.6. The `release-major`,
`release-minor`, and `release-patch` Make targets push tags immediately and
calculate from local tags, so do not use them with a stale local tag set.

### Real-node smoke verification

The Linux amd64 snapshot and installer were exercised on Proxmox VE 9.2.10
using staged release artifacts (not a published GitHub release). Installer
checks rejected missing checksums, missing archive entries in the checksum
manifest, checksum mismatches, and corrupt archives without replacing the
existing binary. Installing into a new user-writable directory does not
require sudo.

A disposable Debian 13 container passed `up`, `ps`, guest execution, and
`down --rm`; its configuration matched 1 core, 256 MB RAM, 128 MB swap, a
2 GB `local-lvm` rootfs, `vmbr0`, and unprivileged isolation. Teardown removed
the container and its VMID mapping. `TestIntegrationContainerLifecycle` passed
on the node using the Go 1.23.0 compiled test binary, including freezer
transitions: a guest counter stopped changing while paused and resumed afterward,
with the same guest init PID.

Further live-node checks covered repeated `up` without replacement, starting a
stopped container, recreating a missing mapped container at the same VMID,
sorted drift-field reporting, explicit recreation, and refusal to destroy a
running container when its replacement template is unavailable.

Native-template command overrides preserved literal environment values and
configured a named static interface. CLI `pause`/`ps`/`up`/`unpause` preserved
frozen state until explicit resume. A real systemd unit inherited environment
values containing quotes, percent specifiers, backslashes, tabs, and newlines;
`TestIntegrationSystemdEnvironment` passed on a disposable Debian 13 container.

OCI nginx conversion was then exercised using an isolated Docker daemon. A
service command override captured its inherited environment before starting
nginx, proving image defaults and canonical environment precedence without
relying on nginx's overwritten process-title/environment memory. Guest
loopback HTTP returned 200, repeated `up` left the guest unchanged, generated
cache files were owner-only, and `down --rm` removed the guest and mapping.

## Contributing

Contributions are welcome! Please feel free to submit a Pull Request.
