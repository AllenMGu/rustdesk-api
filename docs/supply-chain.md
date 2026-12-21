# 构建供应链固定与依赖更新机制（Issue #30 finding 33）

本文档记录本仓库构建供应链的固定策略与依赖更新机制。

## 固定策略

### 1. GitHub Actions（完整 SHA 固定）

`.github/workflows/` 下所有第三方 Action 均固定到完整 commit SHA，并保留版本注释，例如：

```yaml
uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0
```

固定时保持与浮动 tag 当前解析结果一致（同一大版本的最新补丁），避免行为漂移。

**例外（无 release tag，按分支 commit 固定，需手动更新）**：

| Action | 固定方式 |
| --- | --- |
| `jlumbroso/free-disk-space` | `@cf1e78c5…`（main 分支 HEAD，无 tag） |
| `pierotofy/set-swap-space` | `@fc79b3f6…`（master 分支 HEAD，无 tag） |
| `rustdesk-org/arch-makepkg-action` | `@04200739…`（master 分支 HEAD，无 tag） |
| `rustdesk-org/run-on-arch-action` | `@d3fcfbb6…`（amd64-support 分支 HEAD，无 tag） |

`subosito/flutter-action` 的一处用法按仓库既有决策固定在 `v2.12.0`
（见该 Action issue #277），其余 `@v2` 用法固定到 v2 系列当前最新补丁；
升级 flutter-action 前请先确认 issue #277 是否已修复。

### 2. Docker 基础镜像（多架构 manifest digest 固定）

`Dockerfile`、`Dockerfile.dev`、`Dockerfile_full_s6`、`Dockerfile_full_s6_generator`、
`rdgen/Dockerfile` 的基础镜像使用 `image:tag@sha256:…` 多架构 manifest list digest 固定
（`lejianwen/rustdesk-server-s6` 镜像原本即按 digest 固定）。

重新解析 digest 的方法（需要能访问 Docker Hub）：

```bash
TOKEN=$(curl -s "https://auth.docker.io/token?service=registry.docker.io&scope=repository:library/<image>:pull" | jq -r .token)
curl -sI -H "Authorization: Bearer $TOKEN" \
  -H "Accept: application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json" \
  "https://registry-1.docker.io/v2/library/<image>/manifests/<tag>" \
  | grep -i docker-content-digest
```

注意必须使用 manifest **list**（多架构）digest，而非单平台 manifest digest。

`Dockerfile.dev` 中 `crazymax/xgo:${GO_VERSION}` 由构建参数注入版本，
不适用 digest 固定；发布镜像不经过该文件。

### 3. 上游源码

- **RDGEN 客户端构建**：生成器工作流通过 `source_repository` / `source_ref`
  输入拉取上游源码。RDGEN 对正式发布版本传 `refs/tags/<version>`（准不可变），
  nightly 传 `master`（按产品语义浮动）。需要可复现构建时，设置 RDGEN 的
  `RUSTDESK_REF` 环境变量为固定 commit SHA（`rdgen/rdgenerator/views.py`
  的 `_source_ref` 优先返回该值）。
- **Web Client（管理端 UI）**：`build.yml` 新增 `WEBCLIENT_REF` 输入，
  发布构建时可固定到 commit SHA（默认 `master` 保持现有行为）。
  `Dockerfile_full_s6_generator` 的 `WEBCLIENT_REF` 构建参数同理。
  `full-s6-integration.yml` 刻意跟随 master，用于验证与最新 webclient 的兼容性。

### 4. 依赖锁文件

- Go：`go.mod` + `go.sum`（构建时校验）。
- Python（RDGEN）：`rdgen/requirements.txt` 全量 `==` 固定版本。
- npm：webclient 仓库的 `package-lock.json`（`npm ci` 安装）。

## 更新机制

1. **Dependabot（每周）**：`.github/dependabot.yml` 覆盖
   `github-actions`（自动维护 SHA 固定与版本注释）、`gomod`、`pip`（/rdgen）、
   `docker`（/ 与 /rdgen，维护 digest）。PR 需按常规评审合并。
2. **手动更新（无 tag 的 4 个 Action）**：用
   `git ls-remote https://github.com/<owner>/<repo> refs/heads/<branch>`
   获取新 HEAD SHA，替换工作流中的固定 SHA 并更新注释，评审后合并。
3. **digest 更新**：按上文命令重新解析 manifest list digest 后替换；
   Dependabot 的 docker ecosystem 也会提交 digest 更新 PR。
4. **可复现发布**：发布 tag 时建议将 `WEBCLIENT_REF` 与 RDGEN `RUSTDESK_REF`
   固定到对应 commit SHA，并在发布说明中记录。