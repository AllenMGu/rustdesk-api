#!/usr/bin/env bash
# 回归验证 .gitleaks.toml（PR #41 审核 P1 要求）。
#
# 目的：确保敏感信息门禁"既不误伤、也不漏报"——
#   [1/2] 已知误报（整个仓库，含 webclient-v1 子模块）须通过；
#   [2/2] 新增模拟敏感信息（不在白名单内）须被拦（非零退出）。
# 若白名单被误改成"过宽"（例如重新引入目录级豁免），[2/2] 会失败；
# 若默认规则被误关或白名单误伤真实扫描，[1/2] 会失败。
#
# 用法：verify-secret-scan.sh <gitleaks 可执行文件> <仓库根目录>
set -euo pipefail

GL="${1:?usage: verify-secret-scan.sh <gitleaks> <repo-root>}"
REPO="${2:?usage: verify-secret-scan.sh <gitleaks> <repo-root>}"
CONFIG="$REPO/.gitleaks.toml"

# [1/2] 仓库（含已知误报）须通过。
"$GL" detect --no-git --source "$REPO" --config "$CONFIG" \
  --redact --exit-code 0 --no-banner >/dev/null
echo "verify-secret-scan: [1/2] repo clean with .gitleaks.toml — OK"

# [2/2] 新增模拟敏感信息须被拦。运行时构造一个不在白名单内的伪造 OPENSSH 私钥
# （private-key 规则稳定命中；白名单只豁免了具体的 JWT 测试 RSA 密钥特征）。
# 注意：PEM 头/尾用变量拼接、而非字面写入本脚本——否则 gitleaks 扫描本脚本自身
# 就会命中 private-key 规则（PR #41 CI 曾因此失败）。
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
_gl_b='-----BEGIN'; _gl_e='-----END'; _gl_t='OPENSSH PRIVATE KEY'
{
  printf '%s %s-----\n' "$_gl_b" "$_gl_t"
  printf '%s\n' 'ZmFrZWtleWRhdGFmb3JyZWdyZXNzaW9udGVzdG9ubHk='
  printf '%s %s-----\n' "$_gl_e" "$_gl_t"
} > "$TMP/sim_secret.txt"

if "$GL" detect --no-git --source "$TMP" --config "$CONFIG" \
     --redact --exit-code 1 --no-banner >/dev/null 2>&1; then
  echo "verify-secret-scan: [2/2] FAIL — simulated secret was NOT blocked (allowlist too broad?)" >&2
  exit 1
fi
echo "verify-secret-scan: [2/2] new simulated secret blocked — OK"