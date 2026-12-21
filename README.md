# PocketCloud

Self-hosted control panel for a homelab or a few VPS: servers, Docker containers and Compose stacks, shared databases, static and PHP websites with automatic DNS and TLS, backups and a full change audit – all from one web UI.

PocketCloud is a single Go binary built on [PocketBase](https://pocketbase.io) (embedded as a library) with a React UI. Every managed server runs a small **agent container** that dials out to the panel over gRPC with mutual TLS, so servers behind NAT need no open ports. Agent updates are done by a short-lived updater container with automatic rollback.

> **Status: early development.** Milestones M0 to M4 of the [Roadmap](https://github.com/oldbear24/PocketServerManager/issues/40) are built, and of M5 the overview dashboard. Servers connect with one command, report their state and containers, and run commands, with a full change audit and diagnostics (M0, M1). M2 adds container actions one at a time or in bulk, Compose stacks with revisions and import, live logs, metrics, a web terminal, the server page, and shared MariaDB and PostgreSQL servers with a database per application, which an application's own database server can move into and which are upgraded in place or, for a new PostgreSQL major version, by moving databases to a new server. M3 adds the edge proxy, static and PHP sites with the new-site wizard, scheduled tasks and outgoing mail, DNS providers, certificates from ACME (the panel's own included), and domains for containers and LAN names. M4 adds backups with restic: targets on S3, SFTP, a rest-server or a local disk; jobs for volumes, directories, whole stacks and database dumps; restores from snapshots, onto another server too; integrity checks and the handling of locked repositories; per-database backups with weekly restore tests; and a backup of the panel itself, with a recovery kit and a [disaster recovery guide](docs/disaster-recovery.md). The overview dashboard of M5 shows the servers, what needs attention, the command queue, the sites and the backups, live. All of it has run on a real Docker Engine in a cloud VM (amd64), together with enrollment, agent updates and a recovery of the panel on a new machine. Not checked for real yet: arm64, a host behind NAT, a public host (certificates from a public CA, and PHP images and downloads from the internet), and real DNS providers such as Cloudflare: DNS providers and certificates are tested only against fakes of the providers' APIs and against Pebble, Let's Encrypt's test CA. Alerts and notifications, search, roles and API tokens, the security review, the installation guide and the import from Coolify (M6) are still to come; no real Coolify installation has been used.

<img src="design/screenshots/01-overview.png" width="860" alt="PocketCloud overview screen">

## What it will do

- **Servers and agents** – connect a Docker host with one `docker run` and a one-time token; live heartbeat, resource usage and events; one-click agent updates through a temporary updater container that rolls back if the new agent does not come up.
- **Containers and stacks** – Docker inventory and actions, Compose editor with revisions and encrypted secrets, live logs, web terminal.
- **Static sites** – deploy from Git, a ZIP upload or an empty placeholder; builds run in a throwaway container; atomic releases and instant rollback.
- **PHP sites** – WordPress, Laravel or Nette in an isolated PHP-FPM container per site behind the same edge proxy; PHP 8.2–8.5, Composer builds, atomic releases, persistent data outside releases, cron, outgoing mail through a relay.
- **Databases** – shared MariaDB and PostgreSQL servers per host, so apps don't each need their own instance; one database, one user and one private network per app, password rotation, Adminer on demand, per-database backups.
- **Domains and TLS** – connect DNS providers (Cloudflare first); records and certificates (Let's Encrypt or ZeroSSL, HTTP-01 or DNS-01, wildcards) are created, renewed and pushed to the servers automatically. Containers get a domain through a `pocketcloud.domain` label.
- **Backups** – restic jobs for volumes, folders, whole stacks and database dumps to S3/B2, SFTP, a rest-server or a local disk, on a schedule or a `pocketcloud.backup` label; retention, integrity checks, restore tests, and a backup of the panel itself.
- **Overview and alerts** – what needs attention, the command queue, notifications via e-mail, ntfy, Gotify or webhooks.
- **Diagnostics** – a PocketBase plugin with live gRPC connection health per agent, a message trace, agent self-checks, debug bundles and an optional Prometheus endpoint.
- **Change audit** – every configuration change from the UI, the API or the PocketBase dashboard with author, source and field-level diff; append-only, hash-chained, exportable, with one-click revert.
- **Import from Coolify** – read a Coolify installation into a reviewed plan and move it in place (reusing the volumes) or onto a new server, with rollback.

## Architecture

<img src="docs/diagrams/overview.png" width="994" alt="Architecture overview: the browser talks to the panel, agents on each server dial out to the panel over gRPC with mTLS">

Every action becomes a record in the `commands` collection – the command history and the delivery queue at once – and every configuration change lands in an append-only audit log. Logs and terminal sessions stream agent → panel → browser without touching the database.

- [docs/architecture.md](docs/architecture.md) – components, enrollment, gRPC API, command lifecycle, Compose stacks, logs and terminal, metrics, sites/DNS/TLS flow, PHP sites, database servers, backups, diagnostics, change audit, security model
- [docs/data-model.md](docs/data-model.md) – PocketBase collections, those built and those planned
- [docs/migration-from-coolify.md](docs/migration-from-coolify.md) – how a Coolify installation moves to PocketCloud, by hand or with the importer
- [docs/disaster-recovery.md](docs/disaster-recovery.md) – the panel's own backup and recovery kit, and bringing the panel back on a new machine without enrolling the servers again

## Design

Thirteen screens: overview, server detail, Compose stack, static site, new-site wizard (static or PHP), domains & certificates, backups, connecting a server, diagnostics, change audit, PHP site, databases, import from Coolify. See [design/README.md](design/README.md) for screenshots, clickable static previews and the canvas sources.

## Roadmap

| Milestone | Focus |
|---|---|
| [M0 · Foundations](https://github.com/oldbear24/PocketServerManager/milestone/1) | repo and CI, gRPC contract, PocketBase schema, change audit, panel and UI skeletons, key technical decisions |
| [M1 · Agent & connectivity](https://github.com/oldbear24/PocketServerManager/milestone/2) | internal CA and mTLS, agent container, enrollment, command queue, heartbeats, updates, diagnostics plugin, audit page |
| [M2 · Containers, stacks & databases](https://github.com/oldbear24/PocketServerManager/milestone/3) | inventory and actions, Compose stacks, live logs, metrics, terminal, server page, shared database servers |
| [M3 · Sites, domains & TLS](https://github.com/oldbear24/PocketServerManager/milestone/4) | edge proxy, static and PHP sites, DNS providers, ACME, new-site wizard, scheduled tasks, container and LAN domains |
| [M4 · Backups](https://github.com/oldbear24/PocketServerManager/milestone/5) | targets and jobs, retention, restore, integrity checks, per-database backups, panel backup |
| [M5 · Overview, alerts & hardening](https://github.com/oldbear24/PocketServerManager/milestone/6) | dashboard, alerts, search, roles and API tokens, security review, i18n, install guide |
| [M6 · Import from Coolify](https://github.com/oldbear24/PocketServerManager/milestone/7) | migration plan from a Coolify installation, in-place cutover or move to a new server, rollback |

The [Roadmap issue](https://github.com/oldbear24/PocketServerManager/issues/40) tracks every issue by milestone.

## Run the panel locally

You need Go 1.27 and Node 22. [Task](https://taskfile.dev) is the task runner (`go install github.com/go-task/task/v3/cmd/task@latest`).

```sh
task panel                                        # builds the UI and the panel into bin/
mkdir -p dev-data
bin/panel keygen --out dev-data/master.key        # once; the panel does not start without a master key
bin/panel serve --dir dev-data/pb_data --master-key-file dev-data/master.key \
  --http 127.0.0.1:8090 --public-url http://127.0.0.1:8090 --grpc-addr 127.0.0.1:9443
```

`keygen` is not a backup of the key: the recovery kit is (Settings › Recovery kit, see [docs/disaster-recovery.md](docs/disaster-recovery.md)). Never run `keygen` to bring a panel back: a new key opens nothing of the old one.

The panel opens no browser by itself. On the first start its log prints a link with a one-time token: open it to create the first administrator. The panel listens on port 8090 for the UI and the API, and on port 9443 for agents. PocketBase's dashboard is at `/_/`; it needs a superuser, which you create with `bin/panel superuser upsert EMAIL PASSWORD`.

| Flag | Environment variable | Default | Purpose |
|---|---|---|---|
| `--dir` | `POCKETCLOUD_DATA_DIR` | `pb_data` next to the binary | Data directory |
| `--master-key-file` | `POCKETCLOUD_MASTER_KEY_FILE` | `master.key` | The key that encrypts stored secrets; keep a copy elsewhere |
| `--public-url` | `POCKETCLOUD_PUBLIC_URL` | – | The URL people use |
| `--grpc-addr` | `POCKETCLOUD_GRPC_ADDR` | `:9443` | Where the gateway listens |
| `--grpc-public-addr` | `POCKETCLOUD_GRPC_PUBLIC_ADDR` | public URL's host + gRPC port | What agents dial |
| `--https-addr` | `POCKETCLOUD_HTTPS_ADDR` | – | Serve the UI and the API over HTTPS here, with a certificate for the public URL's name from the ACME accounts; `--http` then answers HTTP-01 and redirects |
| `--https-challenge` | `POCKETCLOUD_HTTPS_CHALLENGE` | `auto` | How the CA checks the panel's name: `auto`, `http-01` or `dns-01` |
| `--expect-ca-pin` | `POCKETCLOUD_EXPECT_CA_PIN` | – | The pin (`sha256:…`) the internal CA must have: a start on empty or other volumes fails instead of making a new CA |
| | `POCKETCLOUD_DIAGNOSTICS` | on | `0` turns the diagnostics plugin off |
| | `POCKETCLOUD_METRICS_TOKEN` | – | Enables the Prometheus endpoint `/metrics` with this bearer token |

#### HTTPS without a reverse proxy

Behind a reverse proxy the panel speaks plain HTTP, as above. Without one it can serve HTTPS itself (#63): give it `--https-addr` and an `https://` public URL, and once an ACME account is set in Settings it gets a certificate for that name, renews it and serves it without a restart; until then it serves its internal CA's. With Docker:

```sh
docker run -d --name pocketcloud-panel -p 80:8090 -p 443:8443 -p 9443:9443 \
  -e POCKETCLOUD_HTTPS_ADDR=0.0.0.0:8443 -e POCKETCLOUD_PUBLIC_URL=https://panel.example.com \
  -e POCKETCLOUD_EXPECT_CA_PIN=sha256:… \
  -v pocketcloud:/data -v /srv/master.key:/run/secrets/pocketcloud-master-key:ro \
  ghcr.io/oldbear24/pocketcloud-panel
```

Leave `POCKETCLOUD_EXPECT_CA_PIN` out on the very first start, which makes the internal CA; from then on give it the pin that Settings › Recovery kit shows, so that a start on empty or other volumes fails instead of making a CA no server trusts. Back the panel up and keep its recovery kit as [docs/disaster-recovery.md](docs/disaster-recovery.md) says.

Port 80 must reach the panel's `--http` address for HTTP-01, or the name's zone must be in a connected DNS provider for `--https-challenge dns-01`. The certificate's state and errors are on Domains & TLS, marked *The panel*. Agents are not affected: the gRPC gateway on 9443 keeps the internal CA ([ADR 0007](docs/adr/0007-the-gateway-keeps-the-internal-ca.md)). The install command (`curl https://panel.example.com/api/pc/install.sh`) works once the certificate is issued.

### Without Docker

An agent needs a Docker Engine, but developing does not. `cmd/fakedocker` is an in-memory engine with a few example containers that write a sample log line every 2 seconds (`-chatter 0` turns that off); it is enough for the inventory, container actions, logs and terminals, and it answers the agent's database scripts with made-up numbers. `cmd/fakecompose` stands in for `docker compose`: it reads Compose files with compose-go and creates their containers on that engine, so stacks and database servers can be deployed.

```sh
go build -o bin/fakecompose ./cmd/fakecompose
go run ./cmd/fakedocker &
PANEL=127.0.0.1:9443 CA_PIN=sha256:… TOKEN=ENR-… NAME=dev-box ROLES=docker \
  STATE_DIR=dev-data/agent DOCKER_HOST=tcp://127.0.0.1:2399 DOCKER_CLI=$PWD/bin/fakecompose \
  go run ./cmd/agent run
```

The values for `CA_PIN` and `TOKEN` come from the “Connect a server” page. The agent reads host facts and metrics through its host mount, `/host`; without one it reads the machine's own `/proc`, which only Linux has. For working on the UI, `task dev:panel` and `task dev:web` run the panel and Vite with hot reload.

Both fakes only prove that the panel, the agent and the UI work together and call Docker as intended. They say nothing about how real Docker, Compose, MariaDB or PostgreSQL behave.

### Tests and checks

```sh
task test    # Go and web tests; internal/e2e runs a real panel and real agents over mTLS
task lint    # golangci-lint, buf lint, ESLint
task proto   # regenerates gen/go after changing proto/
task tools   # installs the pinned buf, protoc plugins and golangci-lint
```

## Repository layout

```
cmd/panel       panel binary (PocketBase + gRPC gateway + UI)
cmd/agent       agent (runs as a container)
cmd/updater     temporary container that swaps the agent on update
cmd/fakedocker  in-memory Docker Engine for development and tests
cmd/fakecompose stand-in for `docker compose` against cmd/fakedocker
proto/          gRPC API (buf)
gen/go/         generated code, committed (docs/adr/0005)
migrations/     PocketBase collections as Go migrations
images/         Dockerfiles of the agent, updater and panel images
plugins/        PocketBase plugins: diagnostics
internal/       shared Go packages
web/            React UI (Vite + TypeScript)
design/         UI design: screenshots, static previews, sources
docs/           architecture, data model, decisions (docs/adr/)
```

## License

Not chosen yet.
