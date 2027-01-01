[简体中文](README.zh-CN.md) / [English](../README.md) / [日本語](README.ja.md) / [한국어](README.ko.md) / [繁體中文](README.zh-TW.md)

<h1 align="center">Fast Note Sync Service（Altered v4.0.0 · next 开发版）</h1>

<p align="center">
  <strong>高性能、低延迟的笔记同步、在线管理、远端 REST API 与原生 MCP 服务平台</strong>
  <br>
  <em>基于 Golang + WebSocket（Protobuf / JSON）+ React 构建</em>
</p>

<p align="center">
  <a href="https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/releases"><img src="https://img.shields.io/github/release/SliverWind-GinNoKaze/fast-note-sync-service?style=flat-square" alt="release"></a>
  <a href="../LICENSE"><img src="https://img.shields.io/github/license/SliverWind-GinNoKaze/fast-note-sync-service?style=flat-square" alt="license"></a>
  <a href="https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync/releases"><img src="https://img.shields.io/badge/配套插件-v3.3.256-16a34a?style=flat-square" alt="Plugin v3.3.256"></a>
  <img src="https://img.shields.io/badge/Language-Go-00ADD8?style=flat-square" alt="Go">
</p>

<p align="center">
  配套客户端插件：<a href="https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync">Fast Note Sync Altered（v3.3.256）</a> · 基于 <a href="https://github.com/haierkeys/fast-note-sync-service">haierkeys/fast-note-sync-service</a> 衍生
</p>

> **稳定性里程碑（`v3.10.256` + 客户端 `v3.3.256`）**
>
> `3.10.256`（服务端）与 `3.3.256`（客户端）是经过全面验收的**稳定性里程碑版本**：已完成全量 Go 单元测试、`-race` 并发竞态检测、跨端 Protobuf 协议联调、多端混沌与日志恢复演练，以及真实浏览器 WebGUI 实测，**当前无已知明显缺陷**。

> **Altered 分支使用与兼容说明**
> - **新用户**：直接部署本 Altered 服务端（`v3.10.256`），搭配配套插件（[`SliverWind-GinNoKaze/obsidian-fast-note-sync`](https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync) `v3.3.256`）即可开箱使用。
> - **老用户升级（`3.7.x` / `3.9.x` / `3.10.0`）**：支持原地平滑升级，原有数据库、笔记、附件和设备令牌全部保留；默认开启混合模式（Hybrid），兼容旧版（`<= 3.2.18`）与 vNext（`3.3.x`）客户端共同在线。重大升级前建议先备份配置、数据库与存储目录。
> - **支持双向版本过渡**：不排除原作者后续恢复更新；如果你觉得原作者版本更合适，数据结构保持兼容。
> - **开放社区贡献**：本 GitHub 仓库完全开放贡献，欢迎提交 Issue 和 PR；更新源支持配置 `pull-source: "altered"`（本仓库）或切换回上游 `github` / `cnb`。
> - **协议与实测文档**：[vNext 协议契约](vNext-protocol.md) · [机制设计报告](MECHANISM_DESIGN.md) · [公开测试报告](PUBLIC_TEST_REPORT.md) · [Excalidraw 架构图](architecture/fns-sync-architecture.excalidraw)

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

## ✨ Altered `v3.10.256` 更新亮点

- **全链路稳定性里程碑**：与客户端 `v3.3.256` 联合通过全量单元与 `-race` 并发测试、跨端 Protobuf 测试、多端混沌与中断恢复演练及真实浏览器 WebGUI 验证，**无已知明显 Bug**。
- **vNext 条件同步协议（[协议文档](vNext-protocol.md)）**：
  - 覆盖**笔记、配置、附件、目录**四域的权威版本号与条件提交，内置幂等 `operation_receipt` 断线恢复、结构性冲突检测与结构化冲突快照。
  - 持久化 `sync_journal` 增量回放、资源头查询（支撑客户端单文件推送与核对），以及日志或分页缓存过期后的安全清单回退。
  - 默认启用混合过渡模式（`enable-commit-protocol: true`，严格模式按需开启），并支持可选的最低客户端/协议版本门槛（错误码 `316` / 关闭码 `4426`）。
- **同步上游 WebGUI 并保留分支增强补丁**：
  - 同步最新上游前端静态资源，新增**俄语（`ru`）**界面语言支持。
  - 完整适配并保留分支增强补丁：**同步方向控制**、**设备/客户端信息列**与**同步日志关键词搜索**。
- **独立配置历史控制与非 ASCII 哈希兼容**：
  - 新增独立于笔记历史的配置历史开关与保留上限：`app.setting-history-enabled`（默认 `true`）与 `app.setting-history-keep-versions`（默认 `8`，`0` 表示无限保留），并同步开放至管理配置接口。
  - 兼容非 ASCII 字符 `.obsidian` 配置文件的 UTF-8 / UTF-16 哈希计算，避免跨端误判变更或重复同步。
- **安全与运维增强**：
  - 支持可选关闭本地密码登录（纯 OIDC 登录场景）、优化反向代理 / Cloudflare Tunnel IP 处理与优雅停机流程。

---

## 🎯 核心功能

* **🧰 MCP (Model Context Protocol) 原生支持**：
  * 同时提供 `StreamableHTTP` 与 `SSE` 传输，可直接接入 `Claude Code`、`Cursor`、`Cherry Studio`、`hermes-agent` 等 AI 客户端读写私人笔记与附件，变更通过 WebSocket 实时同步到各端。
* **🚀 REST API 支持**：
  * 提供标准 RESTful 接口用于自动化脚本或 AI 集成，详见 [RESTful API 文档](REST_API.md) 与 [OpenAPI 文档](swagger.yaml)。
* **💻 Web 管理面板**：
  * 内置现代化 React 管理界面（支持中、英、日、韩、俄等多语言），可管理用户、一键复制插件配置、按设备/方向/关键词检索同步日志并在线浏览笔记。
  * 支持 WebGUI OIDC 登录（见 [OIDC 登录运行手册](runbook/OIDC.zh-CN.md)）及可选禁用本地密码登录。
* **🔄 多端实时同步（Protobuf & JSON）**：
  * 支持 Vault 自动创建、毫秒级变更广播、上/下行滑动窗口流水线，以及 vNext 条件提交与持久化 `sync_journal` 回放。
* **🖼️ 附件同步与 📂 目录同步**：
  * 大附件分片并发上传/下载，完整同步文件夹的创建、重命名、移动与删除。
* **⚙️ 配置同步与独立配置历史**：
  * 支持 `.obsidian` 配置文件与 `PDF` 阅读进度同步，提供独立配置历史保留策略与非 ASCII 配置 UTF-8/UTF-16 哈希兼容。
* **📝 笔记历史与 🗑️ 回收站**：
  * 在 WebGUI 或客户端查看、对比和恢复笔记与配置的历史版本；删除的笔记自动进入回收站以便找回。
* **🚫 离线合并与冲突保护**：
  * 支持服务端三路自动合并与结构化冲突快照，安全处理双端离线编辑与删除。
* **🔗 笔记分享**：
  * 支持创建/取消分享、自动解析引用附件、访问统计、访问密码与短链接。
* **🌳 Git 自动化与 ☁️ 多存储备份 / 单向镜像**：
  * 变更自动推送至远端 Git 仓库；支持 S3 / OSS / R2 / WebDAV / 本地存储的定时全量/增量 ZIP 归档、单向镜像同步与过期自动清理。
* **🗄️ 多数据库支持**：
  * 原生支持 SQLite、MySQL 与 PostgreSQL。

---

## 🚀 快速部署

### 适用范围与部署前提（含在线容器 / S3 挂载说明）

在各类宿主机或在线容器平台部署前，请先核对以下运行前提：

| 部署形态 | 适用度 | 关键前提 / 注意事项 |
|---|---|---|
| **VPS / 家庭 NAS / 树莓派 / 本地 Docker** | ✅ **推荐（开箱即用）** | 默认 SQLite + 本地目录挂载即可稳定运行。 |
| **带持久卷的在线容器**（Railway / Fly.io / Zeabur / ClawCloud / Sealos 等） | ✅ **完全可用** | **副本数必须固定为 `1`**；挂载持久卷保留 `/fast-note-sync/storage` 与 `/fast-note-sync/config`；平台网关需支持 WebSocket 长连接。 |
| **无持久卷在线容器 + 挂载 S3 / R2 / OSS 桶**（如 `s3fs` / `rclone mount` / 平台对象存储挂盘） | ⚠️ **有条件可用** | **① 切勿把 SQLite 直接放在 S3/FUSE 上**（缺少 POSIX 锁与 WAL 语义，极易锁库或损坏），**必须外接 MySQL / PostgreSQL**（如 Neon / Supabase / TiDB 等）；<br>**② 附件目录（`storage/uploads`）** 可挂对象存储卷（需留意写后立读一致性与读写延迟）；<br>**③ 临时目录（`storage/temp`）与全文索引** 放容器本地盘，或关闭 Bleve 省内存/IO。 |
| **纯无状态 FaaS**（Vercel / AWS Lambda / CF Workers 等）或 **多副本集群** | ❌ **不适用** | 服务依赖长连接 WebSocket、进程内写队列与同步会话，不支持短生命周期无状态函数，也不支持多实例水平扩容。 |

> **在线容器与低配环境补充提示**：
> - **内置 S3 与挂盘 S3 的区别**：配置中的 S3 / R2 / OSS / MinIO / WebDAV 驱动目前用于**定时云备份与单向归档**；若在线容器本身无持久卷，需依赖平台持久卷或外置数据库 + 对象存储挂盘保障运行时数据不丢。
> - **低内存 / 自动休眠**：256MB–512MB 小内存容器建议在 `config.yaml` 中设置 `app.fts-bleve-enabled: false` 关闭 Bleve 全文索引防 OOM；尽量避免免费容器频繁冷启动/强制休眠导致同步中断。
> - **反代与 Tunnel**：位于独立反向代理或 Cloudflare Tunnel 后方时，请按需配置 `server.trusted-proxies`；Tunnel 场景可将 `security.webgui-login-token-bind-ip` 设为 `false` 避免登录掉线。

---

### 方式一：Docker 部署（推荐 Altered 分支使用）

多架构镜像（`linux/amd64`、`linux/arm64`、`linux/arm/v7`）自动发布至 GitHub Container Registry：

#### Docker Run

```bash
# 1. 拉取 Altered 分支镜像
docker pull ghcr.io/sliverwind-ginnokaze/fast-note-sync-service:latest

# 2. 启动容器
docker run -tid --name fast-note-sync-service \
    -p 9000:9000 \
    -v /data/fast-note-sync/storage/:/fast-note-sync/storage/ \
    -v /data/fast-note-sync/config/:/fast-note-sync/config/ \
    ghcr.io/sliverwind-ginnokaze/fast-note-sync-service:latest
```

#### Docker Compose

创建 `docker-compose.yaml` 文件：

```yaml
services:
  fast-note-sync-service:
    image: ghcr.io/sliverwind-ginnokaze/fast-note-sync-service:latest
    container_name: fast-note-sync-service
    restart: always
    ports:
      - "9000:9000"  # RESTful API & WebSocket 端口（/api/user/sync 为 WebSocket 接口地址）
    volumes:
      - ./storage:/fast-note-sync/storage  # 数据存储
      - ./config:/fast-note-sync/config    # 配置文件
```

启动服务：

```bash
docker compose up -d
```

---

### 方式二：手动二进制 / 飞牛 fnOS 应用包安装

从 [Altered Releases 页面](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/releases) 下载对应平台（`darwin` / `linux` / `windows`）的压缩包或 fnOS `.fpk` 安装包，解压后运行：

```bash
./fast-note-sync-service run -c config/config.yaml
```

---

### 方式三：上游一键安装脚本（安装原版构建）

> 提示：`scripts/quest_install.sh` 默认拉取上游 `haierkeys/fast-note-sync-service` 发布包；如需运行 Altered `v3.10.256`，请使用上方的 Docker 镜像或 Altered Release 二进制包。

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/haierkeys/fast-note-sync-service/master/scripts/quest_install.sh)
```

中国大陆地区可使用腾讯 `cnb.cool` 镜像源：
```bash
bash <(curl -fsSL https://cnb.cool/haierkeys/fast-note-sync-service/-/git/raw/master/scripts/quest_install.sh) --cnb
```

脚本安装后的常用管理命令：`fns [install|uninstall|start|stop|status|update|menu]`。

---

## 📖 使用指南

1. **访问管理面板**：在浏览器打开 `http://{服务器IP}:9000`。
2. **初始化设置**：首次访问需注册账号。*(安全提示：若服务暴露在公网，请在完成首个账号注册后，立即在 `config.yaml` 中设置 `user.register-is-enable: false` 关闭公开注册，并将 `user.admin-uid` 设置为您的管理员 UID（例如 `1`）；设置 `admin-uid > 0` 后，本地文件系统备份 `localfs` 也将仅限管理员使用。)*
3. **配置客户端**：登录管理面板，点击 **“复制 API 配置”**。
4. **连接 Obsidian**：打开 Obsidian 插件初始化向导或设置页面，粘贴刚才复制的配置信息即可。

## 升级后可选的整理步骤

**如果还在使用旧版，或准备回退，请保留现状。** 服务正常启动无需操作。升级所需的常规数据库迁移照常执行，额外的整理由管理员单独确认。手机或电脑上的选择不会替服务器授权。

在使用默认表名且开启自动迁移的 SQLite 服务器上，升级时会检查笔记、附件、文件夹和配置的存储结构。发现可处理的差异后，管理员可以停止服务，在原工作目录用同一份配置运行 `fast-note-sync-service upgrade --review-fields` 查看涉及的账号。直接回车保留现状，输入 `YES` 并回车才会整理。同一版本确认过后不会再次处理。

整理仅补上升级前缺失的文件定位信息，并尝试移除整列都没有数据的旧项目。已有数据、笔记正文和附件不会被删除。每个涉及的数据库单独备份、单独提交。请预留足够空间，并妥善保管命令输出的 `config/backup-*` 目录，里面可能包含私人数据。

若需要回退，先停止服务，另存当前数据库及其日志，再核对账号和备份。恢复旧备份会丢失备份之后的更新。不要把旧数据库与当前的 WAL 或 SHM 文件混用。升级前仍应完整备份，整理时的备份只包含本次涉及的库。

## ⚙️ 配置说明与反向代理

- 默认配置文件为 `config.yaml`（程序会自动在根目录或 `config/` 目录查找），完整示例见 [config/config.yaml](../config/config.yaml)。
- Nginx 反代配置示例见 [scripts/https-nginx-example.conf](../scripts/https-nginx-example.conf)。

---

## 🧰 MCP（模型上下文协议）支持

FNS 原生支持 **MCP (Model Context Protocol)**，同时提供 **StreamableHTTP** 和 **SSE** 两种传输模式，可直接接入 `Claude Code`、`Cursor`、`Cherry Studio`、`hermes-agent` 等 AI 客户端，所有修改均通过 WebSocket 实时同步到各端。

如需使用 Stytch 配置受 OAuth 保护的 MCP 部署，请阅读 [MCP OAuth 与 Stytch 运行手册](runbook/mcp-oauth-stytch.zh-CN.md)。

### 通用请求头参数

- **鉴权 Header**：`Authorization: Bearer <您的 API Token>`（在 WebGUI 的「复制 API 配置」中获取）
- **可选 Header**：`X-Default-Vault-Name: <笔记库名称>`（工具调用未指定 `vault` 参数时的默认仓库）
- **可选 Header**：`X-Client: <客户端类型>`、`X-Client-Version: <客户端版本>`、`X-Client-Name: <客户端名称>`

### StreamableHTTP 模式（推荐）

- **接口地址**：`http://<您的服务器IP或域名>:<端口>/api/mcp`（支持 `POST` / `GET` / `DELETE`）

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

### SSE 模式（向后兼容）

- **接口地址**：`http://<您的服务器IP或域名>:<端口>/api/mcp/sse`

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

## ⏱️ 更新日志与路线图

- ♨️ [查看上游 / 历史更新日志](CHANGELOG.zh-CN.md) · [Altered 分支 Releases](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/releases)

### 路线图进度
- [x] 增加 WebSocket `Protobuf` 传输格式支持，强化同步传输效率。
- [x] 优化离线笔记合并方案，引入结构化冲突检测与处理机制（vNext 条件提交与冲突快照）。
- [ ] 进一步隔离并强化授权机制。
- [ ] 增加 WebGUI 笔记实时更新。
- [ ] 增加客户端点对点消息传送（类似 LocalSend）。
- [ ] 持续完善帮助文档、内网穿透与快速部署方案。

> **欢迎通过提交 Issue 或 PR 分享你的改进建议与新想法。**

---

## 🔗 客户端 & 客户端插件 & 协作项目

* Obsidian Fast Note Sync 插件
  * [Fast Note Sync Altered（配套分支插件）](https://github.com/SliverWind-GinNoKaze/obsidian-fast-note-sync)
  * [Obsidian Fast Note Sync Plugin（原版上游）](https://github.com/haierkeys/obsidian-fast-note-sync) / [cnb.cool 镜像库](https://cnb.cool/haierkeys/obsidian-fast-note-sync)
* 三方客户端
  * [FastNodeSync-CLI](https://github.com/Go1c/FastNodeSync-CLI) — 基于 Python 的双向实时同步命令行客户端，适用于无 GUI 的 Linux 服务器环境。
  * [go-fast-note-sync](https://github.com/erichll/go-fast-note-sync) — 基于 Go 的后台同步守护进程，支持无头 Linux、macOS 与 Windows。
  * [Fast-note-sync-docker](https://github.com/youpingfang/obsidian-note-sync-docker) — 基于 Docker + Python 的容器化仓库与配置同步客户端。
* 协作项目
  * [Share to Save](https://github.com/chenxiccc/Obsidian-Share-to-Save) — 将分享网页 URL 自动保存为 Markdown 笔记的 Obsidian 插件。

---

## ☕ 开源协议、原作者署名与赞助支持

本项目遵循 **Apache-2.0 开源协议**，基于原作者 [haierkeys/fast-note-sync-service](https://github.com/haierkeys/fast-note-sync-service) 衍生。由于原项目近期不常维护，故发起了这个 Altered 分支：由当前维护者亲自评估并持续优化使用体验，后端服务经过多重并发竞态、大库与极端边界测试，测试报告、机制设计说明及架构图均已全部公开。

### Altered 分支维护者（`SliverWind-GinNoKaze`）
- **仓库与贡献**：[SliverWind-GinNoKaze/fast-note-sync-service](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service) · 欢迎提交 [Issue / PR](https://github.com/SliverWind-GinNoKaze/fast-note-sync-service/issues)
- **赞助 / 支持**：*（维护者赞助链接 / 二维码图片待补充）*

### 原作者贡献（`haierkeys`）
- 感谢原作者 [haierkeys](https://github.com/haierkeys/fast-note-sync-service) 打造了 Fast Note Sync Service 的原始基础：

  | Ko-fi *非中国大陆地区*                                                                               |    | 微信扫码打赏 *中国地区*                        |
  |--------------------------------------------------------------------------------------------------|----|------------------------------------------------|
  | [<img src="/docs/images/kofi.png" alt="BuyMeACoffee" height="150">](https://ko-fi.com/haierkeys) | 或 | <img src="/docs/images/wxds.png" alt="微信赞赏" height="150"> |

  - 已支持名单：
    - <a href="https://github.com/haierkeys/fast-note-sync-service/blob/master/docs/Support.zh-CN.md">Support.zh-CN.md</a>
    - <a href="https://cnb.cool/haierkeys/fast-note-sync-service/-/blob/master/docs/Support.zh-CN.md">Support.zh-CN.md (cnb.cool 镜像库)</a>
