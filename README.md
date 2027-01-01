[简体中文](docs/README.zh-CN.md) / [English](README.md) / [日本語](docs/README.ja.md) / [한국어](docs/README.ko.md) / [繁體中文](docs/README.zh-TW.md)

<h1 align="center">Fast Note Sync Service (Altered v4.0.0 · next development build)</h1>

<p align="center">
  <strong>High-performance, low-latency note synchronization, WebGUI administration, REST API, and native MCP server platform</strong>
  <br>
  <em>Built with Golang + WebSocket (Protobuf / JSON) + React</em>
</p>

<p align="center">
  <a href="https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/releases"><img src="https://img.shields.io/github/release/SliverWind-GinNoKaze/fast-note-sync-service?style=flat-square" alt="release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/SliverWind-GinNoKaze/fast-note-sync-service?style=flat-square" alt="license"></a>
  <a href="https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync/releases"><img src="https://img.shields.io/badge/Companion_Plugin-v3.3.256-16a34a?style=flat-square" alt="Plugin v3.3.256"></a>
  <img src="https://img.shields.io/badge/Language-Go-00ADD8?style=flat-square" alt="Go">
</p>

<p align="center">
  Companion plugin: <a href="https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync">Fast Note Sync Altered (v3.3.256)</a> · Derived from <a href="https://github.com/haierkeys/fast-note-sync-service">haierkeys/fast-note-sync-service</a>
</p>

> **Stability Milestone (`v3.10.256` + Client `v3.3.256`)**
>
> `3.10.256` (server) and `3.3.256` (client) represent a thoroughly verified **stability milestone** with **no known obvious bugs**, validated across full Go unit tests, `-race` concurrency detection, cross-end Protobuf protocol tests, multi-peer chaos & journal-recovery tests, and live browser WebGUI verification.

> **Altered Fork Quick Guide & Compatibility**
> - **New users**: Deploy this Altered server (`v3.10.256`) alongside the companion plugin ([`SliverWind-GinNoKaze/obsidian-fast-note-sync`](https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync) `v3.3.256`).
> - **Upgrading from `3.7.x` / `3.9.x` / `3.10.0`**: In-place upgrades keep your database, notes, attachments, and device tokens intact. Hybrid mode is enabled by default so legacy (`<= 3.2.18`) and vNext (`3.3.x`) clients can coexist smoothly during rollout. Back up your config, database, and storage before major upgrades.
> - **Two-way transition friendly**: If upstream resumes updates and you prefer the upstream server, your vault and storage layout remain compatible.
> - **Open to contributions**: GitHub Issues and PRs are welcome. Update checks support `pull-source: "altered"` (this repo) alongside upstream `github` and `cnb`.
> - **Docs & Architecture**: [vNext Protocol Contract](docs/vNext-protocol.md) · [Mechanism Design Report](docs/MECHANISM_DESIGN.md) · [Public Test Report](docs/PUBLIC_TEST_REPORT.md) · [Excalidraw Architecture Diagram](docs/architecture/fns-sync-architecture.excalidraw)

<div align="center">
  <div align="center">
    <a href="/docs/images/vault.png"><img src="/docs/images/vault.png" alt="fast-note-sync-service-preview" width="400" /></a>
    <a href="/docs/images/attach.png"><img src="/docs/images/attach.png" alt="fast-note-sync-service-preview" width="400" /></a>
  </div>
  <div align="center">
    <a href="/docs/images/note.png"><img src="/docs/images/note.png" alt="fast-note-sync-service-preview" width="400" /></a>
    <a href="/docs/images/setting.png"><img src="/docs/images/setting.png" alt="fast-note-sync-service-preview" width="400" /></a>
  </div>
</div>

---

## ✨ What's New in Altered `v3.10.256`

- **Stability Milestone Verification**: Fully tested end-to-end with client `v3.3.256` via Go unit & `-race` tests, cross-end Protobuf suites, multi-peer chaos & crash-recovery drills, and live browser WebGUI testing — **no known obvious bugs**.
- **vNext Conditional Sync Protocol ([`docs/vNext-protocol.md`](docs/vNext-protocol.md))**:
  - Authoritative revisions and conditional commits across **notes, settings, attachments, and folders**, with idempotent `operation_receipt` recovery, structural conflict detection, and structured conflict snapshots.
  - Durable `sync_journal` replay, resource-head lookups (powering single-file push & integrity checks), and safe inventory fallback when journal history or page caches expire.
  - Hybrid rollout by default (`enable-commit-protocol: true`, strict mode opt-in) plus optional minimum client/protocol version gates (`316` / close `4426`).
- **Synced Upstream WebGUI + Fork Enhancements**:
  - Synchronized with the latest upstream frontend assets including **Russian (`ru`) locale** support.
  - Preserves and adapts fork WebGUI patches for **sync-direction controls**, **device/client columns**, and **sync-log search**.
- **Independent Setting History & Non-ASCII Config Hash Compatibility**:
  - Dedicated `app.setting-history-enabled` (default `true`) and `app.setting-history-keep-versions` (default `8`; `0` = keep unlimited) controls independent of note history retention, also manageable via the admin config API.
  - UTF-8 / UTF-16 hash compatibility for non-ASCII `.obsidian` configuration files across desktop, mobile, and server clients.
- **Security & Operations**:
  - Optional disabling of local password login (for OIDC-only deployments), safer reverse-proxy / Cloudflare Tunnel IP handling, and improved graceful shutdown.

---

## 🎯 Key Features

* **🧰 Native MCP (Model Context Protocol) Support**:
  * Integrate FNS as an MCP server (`StreamableHTTP` and `SSE`) into AI clients such as `Claude Code`, `Cursor`, `Cherry Studio`, and `hermes-agent` to read/write notes and attachments with real-time WebSocket fan-out to all online devices.
* **🚀 REST API Support**:
  * Standard REST endpoints for programmatic CRUD operations on Obsidian notes and attachments.
  * See [RESTful API Documentation](docs/REST_API.md) or [OpenAPI Specification](docs/swagger.yaml).
* **💻 Web Admin Panel**:
  * Modern embedded React WebGUI (including English, Chinese, Japanese, Korean, and Russian locales) to manage users, copy plugin API config, inspect sync logs with search/device/direction views, and browse vaults and notes.
  * Supports WebGUI OIDC login (see [OIDC Login Runbook](docs/runbook/OIDC.en.md)) and optional local-password disablement.
* **🔄 Multi-Device Real-Time Sync (Protobuf & JSON)**:
  * Automatic vault creation, millisecond-level broadcast fan-out, sliding-window upload/download pipelining, and vNext conditional sync with durable `sync_journal` replay.
* **🖼️ Attachment & 📂 Folder Sync**:
  * Chunked upload/download with bounded parallel windows for large attachments, plus full folder create/rename/move/delete synchronization.
* **⚙️ Configuration Sync & Independent Setting History**:
  * Synchronizes `.obsidian` configuration files and PDF reading progress, with independent setting-history toggle/retention (`setting-history-enabled`, `setting-history-keep-versions`) and UTF-8/UTF-16 non-ASCII hash compatibility.
* **📝 Note History & 🗑️ Trash Bin**:
  * View, compare, and restore historical versions of notes and configs via WebGUI or the Obsidian plugin; deleted notes move to the trash bin for safe recovery.
* **🚫 Offline Merge & Conflict Protection**:
  * Server-assisted 3-way merge and structured conflict snapshots for offline edits and deletions.
* **🔗 Note Sharing**:
  * Share or unshare notes with automatic attachment resolution, access statistics, password protection, and short URLs.
* **🌳 Git Automation & ☁️ Multi-Storage Backup / One-Way Mirror**:
  * Automatic Git push on changes; scheduled full/incremental ZIP backups and one-way mirror archival to S3, OSS, R2, WebDAV, or local filesystem with automatic expiration cleanup.
* **🗄️ Multi-Database Support**:
  * Native support for SQLite, MySQL, and PostgreSQL.

---

## 🚀 Quick Deployment

### Supported Environments & Deployment Prerequisites (Online Containers / S3 Buckets)

Before deploying on a host or managed container platform, verify these runtime requirements:

| Deployment Target | Suitability | Key Requirements & Notes |
|---|---|---|
| **VPS / Home NAS / Raspberry Pi / Local Docker** | ✅ **Recommended** | Works out of the box with default SQLite and local bind mounts. |
| **Online Containers with Persistent Volumes** (Railway, Fly.io, Zeabur, ClawCloud, Sealos, etc.) | ✅ **Supported** | **Keep replicas strictly at `1`**; mount persistent storage for `/fast-note-sync/storage` and `/fast-note-sync/config`; ensure the platform gateway supports long-lived WebSocket connections. |
| **Ephemeral Online Containers + Mounted S3 / R2 / OSS Bucket** (`s3fs`, `rclone mount`, platform bucket mounts) | ⚠️ **Conditional** | **1. Never place SQLite directly on S3/FUSE** (missing POSIX locking & WAL semantics will corrupt or lock the DB) — **use an external MySQL or PostgreSQL database** (e.g., Neon, Supabase, TiDB);<br>**2. Attachment storage (`storage/uploads`)** can be mounted on an S3-backed volume (mind read-after-write consistency and latency);<br>**3. Keep `storage/temp` and search indexes on local disk** (or disable Bleve to save RAM/IO). |
| **Stateless FaaS** (Vercel, AWS Lambda, CF Workers) or **Multi-replica Clusters** | ❌ **Unsupported** | Relies on long-lived WebSocket sessions, in-process write queues, and single-instance sync state; not compatible with short-lived stateless functions or horizontal multi-instance scaling. |

> **Tips for online containers & constrained instances**:
> - **Built-in S3 vs. mounted S3**: The built-in S3 / R2 / OSS / MinIO / WebDAV drivers are for **scheduled backups and one-way archival**; runtime persistence on ephemeral containers requires a persistent volume or an external SQL database plus bucket mount.
> - **Low RAM & auto-sleep**: On 256–512 MB containers, set `app.fts-bleve-enabled: false` in `config.yaml` to avoid OOM from Bleve indexing, and avoid aggressive idle-sleep killing active sync sessions.
> - **Reverse proxies & Tunnels**: Configure `server.trusted-proxies` when behind an external reverse proxy; with Cloudflare Tunnel, setting `security.webgui-login-token-bind-ip: false` prevents unexpected WebGUI logouts.

---

### Method 1: Docker Deployment (Recommended for Altered Fork)

Pre-built multi-arch images (`linux/amd64`, `linux/arm64`, `linux/arm/v7`) are published to GitHub Container Registry:

#### Docker Run

```bash
# 1. Pull the Altered fork image
docker pull ghcr.io/sliverwind-ginnokaze/fast-note-sync-service:latest

# 2. Start Container
docker run -tid --name fast-note-sync-service \
    -p 9000:9000 \
    -v /data/fast-note-sync/storage/:/fast-note-sync/storage/ \
    -v /data/fast-note-sync/config/:/fast-note-sync/config/ \
    ghcr.io/sliverwind-ginnokaze/fast-note-sync-service:latest
```

#### Docker Compose

Create `docker-compose.yaml`:

```yaml
services:
  fast-note-sync-service:
    image: ghcr.io/sliverwind-ginnokaze/fast-note-sync-service:latest
    container_name: fast-note-sync-service
    restart: always
    ports:
      - "9000:9000"  # RESTful API & WebSocket port (/api/user/sync is the WebSocket endpoint)
    volumes:
      - ./storage:/fast-note-sync/storage  # Data storage
      - ./config:/fast-note-sync/config    # Configuration files
```

Start the service:

```bash
docker compose up -d
```

---

### Method 2: Manual Binary / fnOS Package Installation

Download the latest archive (`darwin`, `linux`, `windows`) or fnOS `.fpk` package from the [Altered Releases page](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/releases), extract it, and run:

```bash
./fast-note-sync-service run -c config/config.yaml
```

---

### Method 3: Upstream One-Click Script (Upstream Builds)

> Note: `scripts/quest_install.sh` targets the upstream `haierkeys/fast-note-sync-service` releases. To run Altered `v3.10.256`, use Docker or the Altered release binaries above.

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/haierkeys/fast-note-sync-service/master/scripts/quest_install.sh)
```

For users in China (`cnb.cool` mirror):
```bash
bash <(curl -fsSL https://cnb.cool/haierkeys/fast-note-sync-service/-/git/raw/master/scripts/quest_install.sh) --cnb
```

Management commands once installed via script: `fns [install|uninstall|start|stop|status|update|menu]`.

---

## 📖 User Guide

1. **Access Admin Panel**: Open `http://{Server_IP}:9000` in your browser.
2. **Initial Setup**: Register an account on your first visit. *(Security notice: If exposed to the public internet, immediately set `user.register-is-enable: false` and configure `user.admin-uid` to your account's UID, e.g. `1`, in `config.yaml` after creating your initial account. When `admin-uid > 0`, local filesystem backup `localfs` is also restricted to the admin user.)*
3. **Configure Client**: Log in to the admin panel and click **"Copy API Config"**.
4. **Connect to Obsidian**: Open the Obsidian plugin Setup Wizard or settings page and paste the configuration you just copied.

## Optional SQLite review after an upgrade

**Keep the current settings if you may need to downgrade.** Normal migrations still run. No client can approve cleanup for the server. SQLite with default table names and automatic migration enabled records eligible differences on upgrade.

After stopping the service, run `fast-note-sync-service upgrade --review-fields` from the original working directory with the same configuration. Review the affected accounts. Enter keeps the existing data and only `YES` followed by Enter approves changes. This choice is specific to the current release.

The review can populate missing path hashes and remove unused, nullable columns only when every value is NULL. Each affected database has its own backup and transaction. Allow enough disk space and protect the private copies under `config/backup-*`. These copies cover only the reviewed databases after normal migrations. Keep a separate full pre-upgrade backup. Restoring an older copy loses later writes. Stop the service and preserve the current database and its logs first. Never mix a restored database with newer WAL or SHM files.

## ⚙️ Configuration & Reverse Proxy

- The default configuration file is `config.yaml` (searched automatically in the working directory or `config/`). View the complete example: [config/config.yaml](config/config.yaml)
- Nginx reverse proxy example: [scripts/https-nginx-example.conf](scripts/https-nginx-example.conf)

---

## 🧰 MCP (Model Context Protocol) Support

FNS natively supports **MCP (Model Context Protocol)** over both **StreamableHTTP** and **SSE** transports, allowing AI clients (`Claude Code`, `Cursor`, `Cherry Studio`, `hermes-agent`, etc.) to read and write notes and attachments while syncing changes in real time via WebSocket.

For OAuth-protected MCP deployments with Stytch, see [docs/runbook/mcp-oauth-stytch.md](docs/runbook/mcp-oauth-stytch.md) ([简体中文](docs/runbook/mcp-oauth-stytch.zh-CN.md), [繁體中文](docs/runbook/mcp-oauth-stytch.zh-TW.md)).

### Common Request Headers

- **Authorization**: `Authorization: Bearer <Your API Token>` (from **Copy API Config** in WebGUI)
- **Optional**: `X-Default-Vault-Name: <Vault Name>` (default vault when a tool call omits `vault`)
- **Optional**: `X-Client: <Client Type>`, `X-Client-Version: <Client Version>`, `X-Client-Name: <Client Name>`

### StreamableHTTP Mode (Recommended)

- **Endpoint**: `http://<Your_Server_IP_or_Domain>:<Port>/api/mcp` (`POST`, `GET`, `DELETE`)

```json
{
  "mcpServers": {
    "fns": {
      "url": "http://<ServerIP>:<Port>/api/mcp",
      "type": "http",
      "headers": {
        "Content-Type": "application/json",
        "Authorization": "Bearer <Token>",
        "X-Default-Vault-Name": "<VaultName>",
        "X-Client": "<Client>",
        "X-Client-Version": "<ClientVersion>",
        "X-Client-Name": "<ClientName>"
      }
    }
  }
}
```

### SSE Mode (Backward Compatible)

- **Endpoint**: `http://<Your_Server_IP_or_Domain>:<Port>/api/mcp/sse`

```json
{
  "mcpServers": {
    "fns": {
      "url": "http://<ServerIP>:<Port>/api/mcp/sse",
      "type": "sse",
      "headers": {
        "Content-Type": "application/json",
        "Authorization": "Bearer <Token>",
        "X-Default-Vault-Name": "<VaultName>",
        "X-Client": "<Client>",
        "X-Client-Version": "<ClientVersion>",
        "X-Client-Name": "<ClientName>"
      }
    }
  }
}
```

---

## ⏱️ Changelog & Roadmap

- ♨️ [View Upstream / Historical Changelog](docs/CHANGELOG.en.md) · [Altered Fork Releases](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/releases)

### Roadmap Status
- [x] WebSocket `Protobuf` transfer format to enhance synchronization efficiency.
- [x] Offline note merging and structured conflict resolution mechanisms (vNext conditional commits & conflict snapshots).
- [ ] Further isolate and harden authorization mechanisms.
- [ ] Real-time note updates in the Web UI.
- [ ] Peer-to-peer message transfer between clients (similar to LocalSend).
- [ ] Expand help documentation and relay gateway / quick-deployment tooling.

> **Suggestions and bug reports are always welcome via GitHub Issues or Pull Requests.**

---

## 🔗 Clients, Client Plugins & Collaboration Projects

* Obsidian Fast Note Sync Plugins
  * [Fast Note Sync Altered (Companion Fork Plugin)](https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync)
  * [Obsidian Fast Note Sync Plugin (Upstream)](https://github.com/haierkeys/obsidian-fast-note-sync) / [cnb.cool mirror](https://cnb.cool/haierkeys/obsidian-fast-note-sync)
* Third-Party Clients
  * [FastNodeSync-CLI](https://github.com/Go1c/FastNodeSync-CLI) — Python CLI client for real-time bi-directional sync on headless Linux environments.
  * [go-fast-note-sync](https://github.com/erichll/go-fast-note-sync) — Go CLI background sync daemon for headless Linux, macOS, and Windows.
  * [Fast-note-sync-docker](https://github.com/youpingfang/obsidian-note-sync-docker) — Containerized Docker + Python sync client for vaults and configs.
* Collaboration Projects
  * [Share to Save](https://github.com/chenxiccc/Obsidian-Share-to-Save) — Obsidian plugin that saves shared web URLs as Markdown notes.

---

## ☕ Attribution, Sponsorship & Support

This project is a derivative work of [haierkeys/fast-note-sync-service](https://github.com/haierkeys/fast-note-sync-service) under the **Apache-2.0 License**. Because the original project has been updated infrequently, this Altered fork was created to keep improving daily usability. Every change is personally evaluated by the maintainer, the backend service has gone through multiple rounds of race-detection, real-vault, and edge-case testing, and all test reports, mechanism design notes, and architecture diagrams are published openly in this repository.

### Altered Fork Maintainer (`SliverWind-GinNoKaze`)
- **Repository & Contributions**: [SliverWind-GinNoKaze/fast-note-sync-service](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service) · [Issues & PRs Welcome](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/issues)
- **Support / Sponsor**: *(Link or QR code placeholder — coming soon)*

### Original Author (`haierkeys`)
- Thank you to [haierkeys](https://github.com/haierkeys/fast-note-sync-service) for creating Fast Note Sync Service:

  | Ko-fi *Outside China*                                                                            |    | WeChat Pay *China*                             |
  |--------------------------------------------------------------------------------------------------|----|------------------------------------------------|
  | [<img src="/docs/images/kofi.png" alt="BuyMeACoffee" height="150">](https://ko-fi.com/haierkeys) | or | <img src="/docs/images/wxds.png" alt="WeChat Pay" height="150"> |

  - Sponsor List:
    - <a href="https://github.com/haierkeys/fast-note-sync-service/blob/master/docs/Support.en.md">Support.en.md</a>
    - <a href="https://cnb.cool/haierkeys/fast-note-sync-service/-/blob/master/docs/Support.en.md">Support.en.md (cnb.cool mirror repository)</a>
