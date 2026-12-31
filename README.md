# RustDesk Full S6 + API + RDGEN

[English](README_EN.md) · [Full S6 部署文档](docs/full-s6-generator.md) · [问题反馈](https://github.com/AllenMGu/rustdesk-api/issues)

[![Build](https://github.com/AllenMGu/rustdesk-api/actions/workflows/build.yml/badge.svg?branch=master)](https://github.com/AllenMGu/rustdesk-api/actions/workflows/build.yml)
[![License](https://img.shields.io/badge/API-MIT-blue.svg)](LICENSE)
[![RDGEN License](https://img.shields.io/badge/RDGEN-GPL--3.0-blue.svg)](rdgen/LICENSE)
[![Web Client License](https://img.shields.io/badge/Web_Client-AGPL--3.0-blue.svg)](https://github.com/AllenMGu/webclient-v1/blob/main/LICENCE)

这是一个面向自托管场景的 RustDesk 一体化仓库。`full-s6-generator`
镜像在同一个 S6 容器中运行 RustDesk Server、RustDesk API、Web 管理后台和
RDGEN 客户端生成器，并通过 GitHub Actions 生成 Windows、Linux、Android
与 macOS 客户端。

> **来源声明：本项目的 Full S6 容器与服务编排基于 [lejianwen/rustdesk-server](https://github.com/lejianwen/rustdesk-server/tree/forapi) 的 S6-overlay 方案，原始镜像为 [`lejianwen/rustdesk-server-s6`](https://hub.docker.com/r/lejianwen/rustdesk-server-s6)。**  
> API 核心来源于
> [lejianwen/rustdesk-api](https://github.com/lejianwen/rustdesk-api)，客户端生成器来源于
> [bryangerlach/rdgen](https://github.com/bryangerlach/rdgen)。本仓库在这些项目基础上完成了
> Full S6 整合、RDGEN 单仓化、安全加固、多平台 GitHub Actions 构建和
> Artifact 主动拉取。它不是 RustDesk 官方项目。

## 项目组成

| 组件 | 作用 | 运行方式 |
|---|---|---|
| `hbbs` | RustDesk ID/信令服务 | S6 服务 |
| `hbbr` | RustDesk 中继服务 | S6 服务 |
| RustDesk API | 登录、地址簿、设备、审计、LDAP/OAuth 等 API | S6 服务，端口 `21114` |
| Web Admin / Web Client | 管理后台和浏览器远程入口 | 由 API 提供 |
| RDGEN | 客户端参数配置、任务管理、安装包下载 | 内部 S6 服务，仅监听 `127.0.0.1:8000` |
| `rdgen-poller` | 查询 Actions、下载并验证 Artifact | S6 后台服务 |
| GitHub Actions | 编译各平台 RustDesk 客户端 | GitHub 托管 Runner |

```mermaid
flowchart TD
    Admin["管理员浏览器"] --> API["API Web :21114"]
    Client["RustDesk 客户端"] --> Server["hbbs / hbbr"]
    API --> RDGEN["RDGEN :8000，仅本机"]
    RDGEN --> Actions["GitHub Actions"]
    Poller["S6 rdgen-poller"] --> Actions
    Poller --> Files["data/rdgen/exe"]
```

## 主要功能

### RustDesk API 与管理后台

- RustDesk 客户端登录、个人地址簿、共享地址簿、群组和标签。
- 用户、设备、地址簿、群组和 OAuth 管理。
- 登录日志、连接日志和文件传输日志。
- LDAP 登录，支持 Active Directory、OpenLDAP、嵌套组、双登录属性和用户信息同步。
- LDAP 启用时仅允许部署配置白名单中的专用本地应急管理员使用本地密码回退；成功和失败尝试写入独立审计表。
- GitHub、Google 和通用 OIDC 登录。
- Web Client 自动获取 API、ID Server、Relay Server、公钥和地址簿。
- 设备管理中的 `Web Client` 按钮使用内置 V1 路径
  `/webclient/#/?id=...`。已删除另一套编号客户端路由、配置与 API。
- Web Client V1 采用参考 RustDesk 1.4.9 客户端的响应式新界面，同时保留现有
  V1 连接协议、API 自动登录、服务器配置、分享链接和地址簿兼容性。
- Web Client V1 提供参考 Web Client V2 的最近连接、收藏、地址簿、账号设备、
  搜索、批量选择和网格/列表视图；可选择个人、自建或获授权的共享地址簿，并按
  地址簿标签筛选，地址簿别名/标签及设备在线状态由 API 自动同步。
- Web Client V1 新增常规、网络、显示、账户和关于设置；主题、语言、服务器、
  默认显示方式、图像质量、远程光标、音频与剪贴板选项会持久化并用于新连接。
  V1 解码器固定为 VP9，因此不会显示无效的 VP8/AV1 选项。
- 管理员临时分享 Web Client 连接。
- Web Client 页面显著提供 AGPL 源码入口；发行包和容器同时包含
  独立仓库 [`AllenMGu/webclient-v1`](https://github.com/AllenMGu/webclient-v1)
  中的完整对应源码归档与可复现构建方式；API 通过 Git 子模块固定精确提交。
- Swagger API 文档和服务器命令管理。
- CLI 重置管理员密码。

### 集成客户端生成器

- 生成器已经合并到本仓库的 `rdgen/`，不再依赖单独的 `AllenMGu/rdgen` 仓库。
- 生成入口位于 API 管理后台的 `系统管理 → 客户端生成器`。
- 生成任务、状态、安装包下载和删除均复用 API 管理员登录。
- 构建配置加密后以 Git blob 传入 Actions，不通过 URL 或 Shell 环境直接拼接敏感表单内容。
- GitHub Actions 不回连 S6；服务器主动查询、下载和验证 Artifact。
- 无需 `GENURL`、公网回调地址、入站 NAT 或 self-hosted runner。
- 支持配置自定义服务器、API 地址、公钥、应用名称、公司名称、文件名、图标、Logo 和永久密码等参数。

### LDAP / Active Directory 管理

管理员可在 `系统管理 → LDAP / Active Directory` 完成 LDAP 启停、连接配置、
用户属性、允许登录组、管理员组、嵌套组、TLS 验证、连接测试、测试用户和配置回滚。
页面内置通用 Active Directory 示例模板，但不会保存或预填 Bind 密码。

页面保存的配置立即生效并持久化到：

```text
宿主机：./data/api/ldap-settings.json
容器内：/app/data/ldap-settings.json
```

配置优先级为：

```text
环境变量 > 页面保存配置 > conf/config.yaml
```

被环境变量控制的字段会在页面显示为只读。Bind 密码使用
`RUSTDESK_API_SETTINGS_KEY` 通过 AES-GCM 加密后保存，API 响应和日志均不回显密码。
请在首次通过页面保存密码前生成并配置该密钥：

```bash
openssl rand -hex 32
```

密钥必须长期保持不变，并随 `.env` 一起备份；密钥丢失后无法解密已保存的 Bind 密码。
LDAP 查询会转义用户输入并限制连接、Bind 和搜索超时。用户名属性可使用英文逗号分隔，
例如 `sAMAccountName,userPrincipalName`，以同时支持裸用户名和 UPN。

#### 本地应急管理员（Break-glass）

应急账户白名单仅由部署人员在 `conf/config.yaml` 中维护，不通过 LDAP 管理页面修改：

```yaml
ldap:
  emergency-local-admin: true
  emergency-local-admin-users:
    - breakglass-admin
```

- 默认关闭；必须同时启用 `emergency-local-admin` 并显式列出账户名。
- 先在用户管理中创建专用本地管理员，再将用户名加入白名单；账户必须启用、`AuthSource=local`、具有管理员权限且配置了本地密码。加入白名单后，该名称会被保留，普通本地注册/创建及 OAuth 自动注册、绑定均不能占用。
- 白名单账户名必须保留为本地专用名称，**不得在 AD/OpenLDAP 中创建同名用户**。目录中发现同名对象时，登录会被拒绝并记录冲突事件。
- 只有目录用户不存在或 LDAP 用户搜索/服务绑定不可用时，才允许尝试本地密码。LDAP 用户密码错误、账户禁用、组策略拒绝或权限同步失败均不得回退。
- 应急认证成功前必须先写入独立审计记录；审计写入失败时拒绝登录。失败尝试同样记录，不保存密码或密码摘要。
- 管理员可通过只读接口查询记录：`GET /api/admin/emergency_auth_audit/list`，支持 `page`、`page_size`、`username` 和 `outcome=success|denied`。
- 应急账户的用户名白名单是部署级配置。修改后需重新加载配置/重启服务；请将本地应急账户凭证放入受控密码保管系统，并定期验证。

将 `RUSTDESK_API_LDAP_ENABLE=false` 设置为环境变量会关闭 LDAP 并恢复所有本地账户的常规认证路径，这不是应急账户回退功能。仅在受控维护窗口用于配置恢复，限制网络访问并在恢复后立即移除。

如需用环境变量强制某个 LDAP 字段，可在 `.env` 中增加对应的
`RUSTDESK_API_LDAP_*` 变量；Compose 会将实际存在的变量传入容器。不要预先写入空变量，
因为只要变量存在，该字段就会被视为环境变量锁定。

如果 LDAP 配置错误导致无法新登录，可先在 `.env` 中临时加入
`RUSTDESK_API_LDAP_ENABLE=false` 并重启容器，使用本地管理员修正页面配置后再移除该变量。
已有管理员会话未过期时，也可以直接使用页面的“恢复上一次配置”。

## 支持的客户端

| 平台 | 架构 | 主要产物 |
|---|---|---|
| Windows | x86_64、x86 | EXE、MSI |
| Android | aarch64、armv7、x86_64 | APK |
| Linux | x86_64 等工作流支持的架构 | DEB、RPM、SUSE RPM、AppImage、Flatpak |
| macOS | Intel x86_64、Apple Silicon aarch64 | DMG |

实际产物取决于所选 RustDesk 源码版本、目标架构和对应工作流。Windows、Android 与 macOS 的正式发布包如需消除系统签名警告，应另外配置代码签名凭据。

## Full S6 部署

以下方式会部署完整的 Server + API + RDGEN。若只需要 API，请参阅[仅运行 API](#仅运行-api)。

### 1. 准备条件

- Linux 服务器，已安装 Docker Compose，或 rootful Podman + `podman-compose`。
- S6 服务器能够主动访问 GitHub HTTPS、GitHub API 和 Actions Artifact 下载地址。
- RustDesk 客户端能够访问 `RUSTDESK_HOST` 对应的服务器端口。
- `AllenMGu/rustdesk-api` 仓库可使用 GitHub Actions。

> RDGEN 构建本身不要求服务器具有公网 IP。若要让公网 RustDesk 客户端连接你的自建服务器，仍需按实际网络环境配置公网地址、端口映射、防火墙或 VPN。

### 2. 配置 GitHub

在 `AllenMGu/rustdesk-api` 的 **Settings → Secrets and variables → Actions** 中创建：

```text
ZIP_PASSWORD=一个独立的高强度随机值
```

该值必须与服务器 `.env` 中的 `RDGEN_ZIP_PASSWORD` 完全相同。

再创建一个仅授权当前仓库的 fine-grained personal access token，并给予：

- `Actions: Read and write`
- `Contents: Read and write`

`Contents` 写权限用于上传未挂到分支上的加密配置 Git blob；`Actions`
权限用于触发工作流、查询运行、下载和删除 Artifact。不要把 Token 写入仓库。

### 3. 获取部署文件

```bash
git clone --recurse-submodules https://github.com/AllenMGu/rustdesk-api.git \
  /opt/rustdesk-full-s6-generator

cd /opt/rustdesk-full-s6-generator
cp .env.full-s6-generator.example .env
chmod 600 .env
```

生成四个不同的内部随机密钥：

```bash
openssl rand -hex 32
openssl rand -hex 32
openssl rand -hex 32
openssl rand -hex 32
```

将四个输出分别写入 `RDGEN_SECRET_KEY`、`RDGEN_INTERNAL_TOKEN`、
`RUSTDESK_API_SETTINGS_KEY` 和 `RUSTDESK_API_JWT_KEY`。四个密钥必须不同，
也不能使用 GitHub Token 或 ZIP 密码代替。

### 4. 配置 `.env`

最小配置示例：

```env
TZ=Asia/Shanghai

RUSTDESK_HOST=rustdesk.example.com
RUSTDESK_API_PUBLIC_URL=https://rustdesk.example.com
RUSTDESK_API_LANG=zh-CN
ENCRYPTED_ONLY=1
MUST_LOGIN=Y
RUSTDESK_API_JWT_KEY=替换为第四个随机值

RUSTDESK_API_SETTINGS_KEY=替换为第三个随机值

RDGEN_GITHUB_USER=AllenMGu
RDGEN_GITHUB_REPOSITORY=rustdesk-api
RDGEN_GITHUB_BRANCH=master
RDGEN_GITHUB_TOKEN=替换为当前仓库的Fine-grained-Token

RDGEN_SECRET_KEY=替换为第一个随机值
RDGEN_INTERNAL_TOKEN=替换为第二个随机值
RDGEN_ZIP_PASSWORD=替换为与Actions中ZIP_PASSWORD相同的值

RUSTDESK_SOURCE_REPOSITORY=AllenMGu/rustdesk
RUSTDESK_SOURCE_REF=master
```

关键变量说明：

| 变量 | 说明 | 默认值 |
|---|---|---|
| `TZ` | 容器时区 | `Asia/Shanghai` |
| `RUSTDESK_HOST` | 客户端可访问的主机名或 IP，不带协议和端口 | 必填 |
| `RUSTDESK_API_PUBLIC_URL` | 浏览器访问 API 的完整 HTTP(S) URL | 必填 |
| `RUSTDESK_API_LANG` | API Web 语言：`zh-CN` 或 `en` | `zh-CN` |
| `ENCRYPTED_ONLY` | 是否只接受加密的 RustDesk 连接：`0`/`1` | `0` |
| `MUST_LOGIN` | 客户端是否必须登录后使用：`N`/`Y` | `N` |
| `RUSTDESK_API_JWT_KEY` | API 签发与 hbbs 校验登录令牌的共享密钥；`MUST_LOGIN=Y` 时必填并保持不变 | 空 |
| `RUSTDESK_API_SETTINGS_KEY` | 加密页面保存的 LDAP Bind 密码；部署后必须保持不变 | 页面保存 LDAP 密码时必填 |
| `RDGEN_SECRET_KEY` | RDGEN Django 随机密钥 | 必填 |
| `RDGEN_INTERNAL_TOKEN` | API 代理访问内部 RDGEN 的独立令牌 | 必填 |
| `RDGEN_GITHUB_TOKEN` | 触发 Actions、查询任务和管理 Artifact | 必填 |
| `RDGEN_ZIP_PASSWORD` | 加密构建配置，必须匹配 Actions Secret | 必填 |
| `RDGEN_GITHUB_POLL_INTERVAL` | 查询构建状态的间隔，单位秒 | `60` |
| `RDGEN_GITHUB_BUILD_TIMEOUT` | 单次构建查询超时，单位秒 | `21600` |
| `RDGEN_WORKERS` | 内部 Gunicorn worker 数量 | `2` |
| `RDGEN_THREADS` | 每个 worker 的线程数 | `4` |
| `RDGEN_DEFAULT_PERMANENT_PASSWORD` | 表单未填写时嵌入客户端的默认永久密码 | 空 |
| `RUSTDESK_SOURCE_REPOSITORY` | 编译使用的 RustDesk 源码仓库 | `AllenMGu/rustdesk` |
| `RUSTDESK_SOURCE_REF` | 固定分支、Tag 或 Commit；非空时覆盖页面版本选择 | `master` |

如果要由页面直接选择 RustDesk 官方 Tag，请设置：

```env
RUSTDESK_SOURCE_REPOSITORY=rustdesk/rustdesk
RUSTDESK_SOURCE_REF=
```

完整模板见 [.env.full-s6-generator.example](.env.full-s6-generator.example)。

### 5. 配置客户端默认值（可选）

```bash
mkdir -p data/api
cp config/rdgen-client-defaults.example.json \
  data/api/rdgen-client-defaults.json
chmod 600 data/api/rdgen-client-defaults.json
```

编辑 `data/api/rdgen-client-defaults.json` 可预设服务器地址、API URL、
应用名称、公司名称和安装包文件名。不要在该文件中保存永久密码、解锁 PIN、
CSRF Token 或其他秘密字段。

默认永久密码只能通过 `.env` 中的 `RDGEN_DEFAULT_PERMANENT_PASSWORD` 设置。

### 6. 启动容器

Podman：

```bash
podman pull ghcr.io/allenmgu/rustdesk-api:full-s6-generator

podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  config >/dev/null

podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  up -d
```

Docker：

```bash
docker compose \
  --env-file .env \
  -f docker-compose.full-s6-generator.yaml \
  pull

docker compose \
  --env-file .env \
  -f docker-compose.full-s6-generator.yaml \
  up -d
```

检查状态：

```bash
podman ps --filter name=rustdesk-full-s6-generator
podman logs --since 10m rustdesk-full-s6-generator 2>&1 | tail -n 200
```

### 7. 网络与访问地址

Compose 使用 `network_mode: host`。服务器防火墙至少需要按使用场景放行：

| 端口 | 协议 | 用途 |
|---|---|---|
| `21114` | TCP | RustDesk API / Web Admin |
| `21115` | TCP | NAT 类型测试 |
| `21116` | TCP、UDP | RustDesk ID/信令服务 |
| `21117` | TCP | RustDesk Relay |
| `21118` | TCP | WebSocket ID 服务 |
| `21119` | TCP | WebSocket Relay |
| `8000` | TCP | RDGEN 内部服务，必须保持仅本机访问 |

`full-s6-generator` 默认从 `lejianwen/rustdesk-server-s6:v0.1.2` 的固定
manifest digest 复制
`hbbs` 和 `hbbr`。该 `forapi` 构建支持 RustDesk 桌面客户端（`>= 1.4.1`）
直接通过 `21118/21119` 使用 WebSocket。若将构建参数
`RUSTDESK_SERVER_IMAGE` 改回官方 `rustdesk/rustdesk-server-s6`，端口仍可能监听，
但桌面客户端注册不受支持；浏览器 Web Client 与桌面客户端的适用范围不同。

使用 firewalld 的示例：

```bash
firewall-cmd --permanent --add-port=21114-21119/tcp
firewall-cmd --permanent --add-port=21116/udp
firewall-cmd --reload
```

建议使用 Nginx、Caddy 或其他反向代理为 `21114` 提供 HTTPS。不要把 `8000` 映射或开放给外部网络。

管理后台：

```text
https://你的API域名/_admin/
```

初次启动时，`admin` 用户的随机密码会写入容器日志。登录后请立即修改密码。

## RDGEN 构建流程

1. 管理员在 API Web 中填写并提交客户端配置。
2. API 使用 `RDGEN_INTERNAL_TOKEN` 访问仅监听本机的 RDGEN。
3. RDGEN 校验配置，加密后上传为当前仓库中的未引用 Git blob。
4. RDGEN 按平台触发本仓库根目录中的生成器工作流。
5. GitHub Actions 编译客户端，并上传 `rdgen-<构建UUID>` 或 `rdgen-<构建UUID>-<目标>` Artifact。
6. S6 中的 `rdgen-poller` 定时查询运行状态并主动下载 Artifact。
7. Poller 校验该平台要求的所有产物后，将文件保存到持久化目录。
8. 本地文件完整落盘后，Poller 才删除该次运行的远端 Artifact；下载失败会在下一轮重试。

安装包保存在：

```text
/opt/rustdesk-full-s6-generator/data/rdgen/exe/<构建UUID>/<生成文件>
```

容器内对应路径为：

```text
/opt/rdgen/exe/<构建UUID>/<生成文件>
```

## 持久化数据

| 宿主机目录 | 内容 |
|---|---|
| `data/server` | RustDesk Server 数据库、公钥和私钥 |
| `data/api` | API 数据库、配置和 RDGEN 客户端默认值 |
| `data/rdgen/database` | RDGEN 数据库 |
| `data/rdgen/exe` | 已下载的各平台客户端安装包 |
| `data/rdgen/png` | 生成器上传的图标和 Logo |
| `data/rdgen/temp-zips` | 临时加密配置包 |

这些路径通过 bind mount 保存在宿主机。更新或重建容器不会删除数据，但不要删除部署目录中的 `data`。

## 从原版 S6 迁移数据库和密钥

本节适用于从 `lejianwen/rustdesk-server-s6` 或兼容的 S6 部署迁移到本仓库的
`full-s6-generator`。迁移会保留 RustDesk Server 的设备数据库、服务器密钥和
RustDesk API 数据；原版 S6 不包含 RDGEN，因此 RDGEN 数据库会在 Full S6
首次启动时新建。

> **不要让旧 S6 和 Full S6 同时运行。** 两个容器会占用相同端口，也不能同时写入同一份 SQLite 数据库。必须先停止旧容器，再复制数据。

### 1. 确认旧容器的真实挂载路径

原版 S6 文档的默认挂载是：

| 旧容器路径 | 旧宿主机默认路径 | Full S6 目标路径 |
|---|---|---|
| `/data` | `/data/rustdesk/server` | `data/server` |
| `/app/data` | `/data/rustdesk/api` | `data/api` |

先查看旧容器，不能只根据表格猜测。以下示例使用 Podman；Docker 用户将
`podman` 替换为 `docker`：

```bash
old_s6_container=rustdesk-server

podman inspect "$old_s6_container" \
  --format '{{range .Mounts}}{{println .Source "->" .Destination}}{{end}}'
```

记录实际映射到 `/data` 和 `/app/data` 的两个宿主机目录。下文假设它们分别是
`/data/rustdesk/server` 和 `/data/rustdesk/api`；如果检查结果不同，必须修改变量。

如果 API 使用 MySQL 或 PostgreSQL，`/app/data` 不是外部数据库本身。需要保留原数据库，
并把相同的数据库连接配置提供给 Full S6；不要把本节的目录复制当作外部数据库迁移。

### 2. 停止旧 S6 并制作一致性备份

先确认旧容器名称无误，再停止它，避免复制过程中数据库仍在写入：

```bash
old_s6_container=rustdesk-server
old_server_dir=/data/rustdesk/server
old_api_dir=/data/rustdesk/api
new_deploy_dir=/opt/rustdesk-full-s6-generator
migration_stamp="$(date +%Y%m%d-%H%M%S)"
migration_backup_dir="/opt/rustdesk-s6-backup-${migration_stamp}"

podman stop "$old_s6_container"

install -d -m 0700 "$migration_backup_dir"
cp -a "$old_server_dir" "$migration_backup_dir/server"
cp -a "$old_api_dir" "$migration_backup_dir/api"
```

后续步骤继续使用这些变量，请在同一个 root Shell 中执行；如果中途重新登录，先重新定义
`old_s6_container`、`old_server_dir`、`old_api_dir`、`new_deploy_dir`、
`migration_stamp` 和 `migration_backup_dir`，不要使用空变量继续操作。

确认备份中至少能看到 Server 数据和密钥：

```bash
find "$migration_backup_dir/server" -maxdepth 1 -type f -printf '%f\n'
find "$migration_backup_dir/api" -maxdepth 2 -type f -printf '%P\n'
```

Server 目录通常包含 `db_v2.sqlite3`、`id_ed25519` 和 `id_ed25519.pub`。
文件名可能随 Server/API 版本和数据库配置不同，以实际挂载目录为准。

### 3. 复制到 Full S6 数据目录

如果 Full S6 从未启动，直接创建目标目录并复制：

```bash
install -d -m 0750 \
  "$new_deploy_dir/data/server" \
  "$new_deploy_dir/data/api" \
  "$new_deploy_dir/data/rdgen/database" \
  "$new_deploy_dir/data/rdgen/exe" \
  "$new_deploy_dir/data/rdgen/png" \
  "$new_deploy_dir/data/rdgen/temp-zips"

cp -a "$old_server_dir/." "$new_deploy_dir/data/server/"
cp -a "$old_api_dir/." "$new_deploy_dir/data/api/"
```

如果 Full S6 已经启动过，先停止它，并把它已经生成的数据目录改名保留，禁止直接覆盖：

```bash
podman stop rustdesk-full-s6-generator 2>/dev/null || true

mv "$new_deploy_dir/data/server" \
  "$new_deploy_dir/data/server.before-s6-migration-${migration_stamp}"
mv "$new_deploy_dir/data/api" \
  "$new_deploy_dir/data/api.before-s6-migration-${migration_stamp}"

install -d -m 0750 \
  "$new_deploy_dir/data/server" \
  "$new_deploy_dir/data/api"

cp -a "$old_server_dir/." "$new_deploy_dir/data/server/"
cp -a "$old_api_dir/." "$new_deploy_dir/data/api/"
```

### 4. 验证密钥和数据库没有改变

私钥和公钥必须与旧 S6 完全一致，否则现有客户端会把 Full S6 识别为另一台服务器：

```bash
test -s "$new_deploy_dir/data/server/id_ed25519"
test -s "$new_deploy_dir/data/server/id_ed25519.pub"

cmp "$old_server_dir/id_ed25519" \
  "$new_deploy_dir/data/server/id_ed25519"
cmp "$old_server_dir/id_ed25519.pub" \
  "$new_deploy_dir/data/server/id_ed25519.pub"

sha256sum \
  "$old_server_dir/id_ed25519" \
  "$new_deploy_dir/data/server/id_ed25519"
sha256sum \
  "$old_server_dir/id_ed25519.pub" \
  "$new_deploy_dir/data/server/id_ed25519.pub"
```

两组 SHA-256 必须分别相同，`cmp` 正常时没有输出。再检查数据库文件存在且不是空文件：

```bash
find "$new_deploy_dir/data/server" \
  -maxdepth 1 -type f -size +0c -name '*.sqlite*' -printf '%f %s bytes\n'
find "$new_deploy_dir/data/api" \
  -maxdepth 2 -type f -size +0c -printf '%P %s bytes\n'
```

如果旧 S6 通过 `KEY_PRIV`/`KEY_PUB` 环境变量或 Docker Secret 提供密钥，但旧挂载目录中
没有 `id_ed25519` 和 `id_ed25519.pub`，此时不要启动 Full S6。应使用原来的配置和持久化目录
再启动一次旧 S6，让它把同一密钥写入 `/data`，停止后重新执行备份和复制。不要把私钥粘贴到
Shell 命令、README、聊天记录或 Git 仓库中。

### 5. 配置并启动 Full S6

复制数据不会迁移容器环境变量。请在新部署的 `.env` 中重新配置服务器地址、API 地址、
登录策略和 RDGEN 变量。旧部署若还使用 LDAP、`RUSTDESK_API_JWT_KEY` 或
外部数据库变量，也必须把对应值
迁移到新部署的 `.env`。当前 Compose 会显式传递 JWT 密钥，并通过 `env_file` 传递其余
已配置变量；环境变量仍具有最高配置优先级。配置完成后执行：

```bash
cd "$new_deploy_dir"

podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  config >/dev/null

podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  up -d
```

Compose 中的 `:Z` 会在启用 SELinux 的 Podman 主机上重新标记目标目录。启动后检查：

```bash
podman ps --filter name=rustdesk-full-s6-generator
podman logs --since 10m \
  rustdesk-full-s6-generator 2>&1 | tail -n 200

podman inspect rustdesk-full-s6-generator \
  --format '状态={{.State.Status}} 健康={{if .State.Health}}{{.State.Health.Status}}{{else}}未配置{{end}}'
```

最后使用原来的管理员账号登录 API，确认用户、设备和地址簿存在，并用一个原有客户端测试
ID Server、Relay 和登录。确认迁移成功前，不要删除旧目录和 `$migration_backup_dir`。

### 6. 回滚

如果新容器无法启动或数据不正确，停止 Full S6，然后重新启动仍指向旧数据目录的原 S6：

```bash
podman stop rustdesk-full-s6-generator 2>/dev/null || true
podman start "$old_s6_container"
```

本流程使用复制而不是移动旧数据，因此只要未删除旧挂载目录，回滚不会依赖新容器。

## 更新 Full S6 镜像

确认没有正在生成的客户端后执行：

```bash
cd /opt/rustdesk-full-s6-generator

cp -a .env ".env.bak.$(date +%Y%m%d-%H%M%S)"
git pull --ff-only origin master

podman pull ghcr.io/allenmgu/rustdesk-api:full-s6-generator
podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  up -d --force-recreate
```

如果当前目录有未提交的本地修改，先运行 `git status --short` 并处理差异，
不要强制覆盖。若 `podman-compose` 不支持 `--force-recreate`，可删除并重建容器；
只要 `data` 目录仍在，持久化数据不会丢失。

不要执行会删除镜像和卷的全局清理命令，也不要删除 `/opt/rustdesk-full-s6-generator/data`。

## 常用管理命令

### 查看 S6 服务日志

```bash
podman logs --since 30m rustdesk-full-s6-generator 2>&1 | tail -n 300
```

### 重置 API 管理员密码

```bash
read -rsp "New admin password: " api_admin_new_password
echo

podman exec -w /app \
  rustdesk-full-s6-generator \
  ./apimain reset-admin-pwd "$api_admin_new_password"

unset api_admin_new_password
```

### 手动查询一次 GitHub 构建

```bash
podman exec --user rdgen -w /opt/rdgen \
  rustdesk-full-s6-generator \
  /opt/rdgen/.venv/bin/python manage.py poll_github_artifacts --once
```

### 查看 Artifact 轮询进程

```bash
podman exec rustdesk-full-s6-generator \
  sh -c "ps -ef | grep '[p]oll_github_artifacts'"
```

## 常见问题

### `RuntimeError: Set RDGEN_INTERNAL_TOKEN`

新版本要求独立的内部通信令牌。生成一次并长期保留：

```bash
openssl rand -hex 32
```

将结果写入 `.env`：

```env
RDGEN_INTERNAL_TOKEN=生成的64位十六进制随机值
```

然后重新执行 `podman-compose ... up -d`。不要每次更新镜像时重新生成。

### Actions 无法触发或返回 403

检查：

- `RDGEN_GITHUB_USER=AllenMGu`
- `RDGEN_GITHUB_REPOSITORY=rustdesk-api`
- `RDGEN_GITHUB_BRANCH=master`
- Token 仅授权当前仓库，并具有 `Actions: Read and write`、`Contents: Read and write`
- Token 未过期，也未被组织策略阻止

### Actions 已成功，但服务器没有安装包

依次检查：

1. 管理后台中的任务 `run_id`、`status` 和 `last_error`。
2. `rdgen-poller` 是否正在运行。
3. 服务器是否能访问 GitHub API 与 Artifact 下载地址。
4. `data/rdgen/exe` 是否可写以及磁盘空间是否充足。
5. 手动运行一次 `poll_github_artifacts --once` 并观察输出。

### 更新后容器不存在

如果镜像已经成功拉取，但 Compose 在变量校验阶段失败，容器不会被创建。先修复 `.env` 中提示缺失的变量，再运行：

```bash
podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  config >/dev/null && \
podman-compose \
  -f docker-compose.full-s6-generator.yaml \
  up -d
```

### 非 Windows 平台没有出现在 Actions

必须使用包含以下根工作流的新版本仓库与镜像：

- `.github/workflows/generator-android.yml`
- `.github/workflows/generator-linux.yml`
- `.github/workflows/generator-macos.yml`

旧容器即使仓库工作流已经存在，API 后端也可能仍限制平台选择，因此仓库和 `full-s6-generator` 镜像需要一起更新。

## 仅运行 API

如果已有独立的 RustDesk Server，只需要 API 和 Web 管理后台，可以运行普通镜像：

```bash
podman run -d \
  --name rustdesk-api \
  --restart unless-stopped \
  -p 21114:21114 \
  -v /data/rustdesk/api:/app/data:Z \
  -e TZ=Asia/Shanghai \
  -e RUSTDESK_API_LANG=zh-CN \
  -e RUSTDESK_API_RUSTDESK_ID_SERVER=rustdesk.example.com:21116 \
  -e RUSTDESK_API_RUSTDESK_RELAY_SERVER=rustdesk.example.com:21117 \
  -e RUSTDESK_API_RUSTDESK_API_SERVER=https://rustdesk.example.com \
  -e RUSTDESK_API_RUSTDESK_KEY='<rustdesk-public-key>' \
  ghcr.io/allenmgu/rustdesk-api:latest
```

API 配置文件为 [conf/config.yaml](conf/config.yaml)。环境变量与配置项一一对应，
变量使用 `RUSTDESK_API_` 前缀。数据库支持 SQLite、MySQL 和 PostgreSQL；
不配置外部数据库时默认使用 SQLite。

Swagger 地址：

- 管理接口：`/admin/swagger/index.html`
- 客户端接口：`/swagger/index.html`

Swagger 默认不公开，可通过配置显式启用。

## 源码与镜像构建

普通 API 使用 `Dockerfile`，Full S6 使用 `Dockerfile_full_s6`，带客户端生成器的一体化镜像使用 `Dockerfile_full_s6_generator`。

两份 Full S6 Dockerfile 默认固定使用
`lejianwen/rustdesk-server-s6:v0.1.2@sha256:eabc3d1a845b0bbb717b819c36627a261931d7325fcf5dff0a8605645a3cce62`，
以保留桌面客户端 WebSocket、
`MUST_LOGIN` 和 JWT 校验。仅在明确接受这些功能差异时，才通过
`RUSTDESK_SERVER_IMAGE` 构建参数替换服务端基础镜像。

本地构建 Full S6 Generator 示例：

```bash
docker build \
  --build-arg BUILDARCH=amd64 \
  -f Dockerfile_full_s6_generator \
  -t rustdesk-api:full-s6-generator .
```

Web Client V1 不是只提供 `main.dart.js`。完整对应源码单独发布在
[`AllenMGu/webclient-v1`](https://github.com/AllenMGu/webclient-v1)，API 仓库通过
`webclient-v1` Git 子模块固定精确提交。其完整 RustDesk 源码固定在
[`JelleBuning/rustdesk@47a7b7313bb906ebdae36bd16838bdefa8853639`](https://github.com/JelleBuning/rustdesk/commit/47a7b7313bb906ebdae36bd16838bdefa8853639)，
并保留 GNU AGPL v3 全文、原始版权声明和第三方通知。校验与构建：

当前界面修改以完整 Dart 源码保存在子模块的 `overrides/flutter/`，构建时覆盖固定
V1 源码快照。它只更新顶栏、连接卡片、最近会话和菜单视觉，不声称是 RustDesk
1.4.9 预览 Web 核心的构建。更新后 `main.dart.js` SHA-256 为
`fef91c15fa4b29d527878aea9f0a923b8b53a6aaaee4d99c61c926caddc74253`。

分类导航参考 Web Client V2，但浏览器不具备桌面客户端 UDP 局域网发现能力。因此
“设备”分类显示当前登录账号在 API 中已登记的设备及心跳在线状态，而不是不可靠的
浏览器局域网扫描。收藏和视图偏好保存在当前浏览器本地。

```bash
./webclient-v1/verify-source.sh
./webclient-v1/build.sh /tmp/rustdesk-webclient-v1
```

详细证据链、固定 Flutter 工具链和产物哈希见
[`webclient-v1/PROVENANCE.md`](https://github.com/AllenMGu/webclient-v1/blob/main/PROVENANCE.md)。
克隆已有 API 工作区后可运行 `git submodule update --init --recursive` 补齐源码。
运行时可通过
`/webclient/SOURCE.html` 或 `/webclient-source/` 获取。

发布工作流会生成 amd64、arm64 和 armv7l 镜像并创建多架构 manifest，仅发布到 GHCR（Docker Hub 推送路径已随 `DOCKER_USERNAME` / `DOCKER_ACCESS_TOKEN` 凭据清理移除）。若只想构建不发布，可在手动运行 `Build` 工作流时设置：

```text
SKIP_GHCR=true
```

RDGEN 的开发与测试说明见 [rdgen/README.md](rdgen/README.md)，完整生产部署细节见 [docs/full-s6-generator.md](docs/full-s6-generator.md)。

## 安全建议

- 使用 HTTPS 访问管理后台和 API。
- 保持 `RDGEN_BIND_HOST=127.0.0.1`，禁止外部访问 `8000/tcp`。
- GitHub Token 只授权 `AllenMGu/rustdesk-api`，不要授予账户级或其他仓库权限。
- `RDGEN_SECRET_KEY`、`RDGEN_INTERNAL_TOKEN`、`RDGEN_ZIP_PASSWORD` 必须使用不同的随机值。
- 设置 `MUST_LOGIN=Y` 时必须同时配置独立的 `RUSTDESK_API_JWT_KEY`，并在 API 与 hbbs 间保持一致；密钥为空时容器会在启动 `hbbs` 前退出。
- 不要把 `.env`、永久密码、GitHub Token、签名证书或 RustDesk 私钥提交到 Git。
- 默认配置只会把 `/data/id_ed25519.pub` 公钥复制给生成器，私钥不会复制到 RDGEN。
- 生成器中的永久密码会被嵌入客户端，泄露后应立即轮换并重新生成客户端。
- 定期更新镜像和 RustDesk 源码，并在生产发布前验证自定义客户端的签名和来源。

## 来源、许可证与致谢

本仓库整合和修改了多个开源项目：

| 项目 | 用途 | 来源 |
|---|---|---|
| RustDesk Server S6 | Full S6 容器、S6 服务编排与 Server/API 整合基础 | [源码：lejianwen/rustdesk-server `forapi`](https://github.com/lejianwen/rustdesk-server/tree/forapi)；[镜像：lejianwen/rustdesk-server-s6 `v0.1.2`](https://hub.docker.com/r/lejianwen/rustdesk-server-s6/tags) |
| RustDesk API | Go API、Web Admin、Web Client 与管理功能 | [lejianwen/rustdesk-api](https://github.com/lejianwen/rustdesk-api) |
| RustDesk Web Client V1 | 浏览器远程客户端，GNU AGPL v3 | [独立仓库、完整对应源码与提交](https://github.com/AllenMGu/webclient-v1) |
| RDGEN | 自定义 RustDesk 客户端生成器 | [bryangerlach/rdgen](https://github.com/bryangerlach/rdgen) |
| RustDesk | 远程桌面客户端与服务端上游 | [rustdesk/rustdesk](https://github.com/rustdesk/rustdesk) |
| s6-overlay | 容器内服务初始化与监管 | [just-containers/s6-overlay](https://github.com/just-containers/s6-overlay) |

其中，**本仓库 Full S6 方案的直接来源是 `lejianwen/rustdesk-server` 中的
S6-overlay 方案及其 `lejianwen/rustdesk-server-s6` 镜像**。
本仓库的主要二次开发内容包括：

- 将 RDGEN 全部代码迁入 `rustdesk-api` 单仓库。
- 将 API、RDGEN、`hbbs`、`hbbr` 和 Poller 纳入同一个 S6 生命周期。
- 将客户端生成改为 GitHub Artifact 出站拉取模式。
- 增加内部代理鉴权、输入校验、上传限制和 Artifact 访问控制。
- 恢复并适配 Windows、Linux、Android 和 macOS 多平台构建。

根目录 API 代码使用 [MIT License](LICENSE)。`rdgen/` 组件保留其 [GNU GPL v3](rdgen/LICENSE)。
`webclient-v1/` 子模块和 `resources/web/` 不适用根目录 MIT 许可，而按
[GNU AGPL v3](https://github.com/AllenMGu/webclient-v1/blob/main/LICENCE) 提供；
完整对应源码、原始版权声明和构建材料保存在独立仓库，并随发行物保留。
其他上游组件和生成产物分别适用各自许可证。

感谢以上项目的维护者和所有贡献者。
