#!/usr/bin/env bash
# 回归验证 .gitleaks.toml（PR #41 审核 P2-1 / P2-2 / P2-3）。
#
# 验证敏感信息白名单"既不误伤也不漏报"。仓库自身的清洁性由 CI 的正式
# gitleaks 扫描步骤负责（--exit-code 1，命中即失败）；本脚本**不再重复扫描
# 仓库**（PR #41 审核 P2-1：原步骤用 --exit-code 0，命中也返回成功，且与
# 正式扫描重复），只验证白名单的"拦截"行为。
#
# 退出码判定（PR #41 审核 P2-2）：用独立的 --exit-code 42 标记"发现命中"，
# 以区分三种结果——
#   42      = 命中被拦（预期，通过）；
#   0       = 未命中（白名单过宽/漏报，失败）；
#   其他值  = 扫描器异常退出（如 126/1/2，失败）。
# 仅 42 视为"拦截成功"，其余一律判失败（原脚本把所有非零都当作拦截成功）。
#
# 位置覆盖（PR #41 审核 P2-3）：除"全新模拟敏感信息"外，还在**原来被豁免的
# 位置**（测试夹具文件 lib/jwt/jwt_test.go、打包前端目录 resources/web/）各放
# 一个**值不同**的模拟敏感信息，逐一独立验证仍被拦——防止将来重新引入整文件/
# 目录级豁免而漏报。每个位置用**独立临时目录单独扫描**，避免彼此掩盖造成假通过。
#
# 用法：verify-secret-scan.sh <gitleaks 可执行文件> <仓库根目录>
set -euo pipefail

GL="${1:?usage: verify-secret-scan.sh <gitleaks> <repo-root>}"
REPO="${2:?usage: verify-secret-scan.sh <gitleaks> <repo-root>}"
CONFIG="$REPO/.gitleaks.toml"

# 运行 gitleaks 并捕获退出码（不用 set -e 中断，自行判定）。
gitleaks_rc() {
  local src="$1" rc=0
  set +e
  "$GL" detect --no-git --source "$src" --config "$CONFIG" \
    --redact --exit-code 42 --no-banner >/dev/null 2>&1
  rc=$?
  set -e
  return "$rc"
}

# PEM 头/尾用变量拼接、密钥体为运行时参数，避免本脚本自身嵌入字面私钥而被
# gitleaks 扫中（private-key 规则需要完整的 PEM 私钥头尾且 body 达到长度阈值）。
_gl_b='-----BEGIN'; _gl_e='-----END'; _gl_t='OPENSSH PRIVATE KEY'
make_fake_key() {
  printf '%s %s-----\n%s\n%s %s-----\n' "$_gl_b" "$_gl_t" "$1" "$_gl_e" "$_gl_t"
}

# 三个相互独立的临时目录，分别验证三个位置；退出时统一清理。
TMP_SIM="$(mktemp -d)"; TMP_JWT="$(mktemp -d)"; TMP_WEB="$(mktemp -d)"
trap 'rm -rf "$TMP_SIM" "$TMP_JWT" "$TMP_WEB"' EXIT

# [1/3] 全新模拟敏感信息（不在白名单内、任意路径）须被拦。
make_fake_key 'ZmFrZWtleWRhdGFmb3JyZWdyZXNzaW9udGVzdG9ubHk=' > "$TMP_SIM/sim_secret.txt"
rc=0; gitleaks_rc "$TMP_SIM" || rc=$?
if [ "$rc" -ne 42 ]; then
  echo "verify-secret-scan: FAIL [1/3] expected exit 42 (new secret blocked), got $rc" >&2
  exit 1
fi
echo "verify-secret-scan: [1/3] new simulated secret blocked — OK"

# [2/3] 原被豁免的测试夹具文件路径 lib/jwt/jwt_test.go 下、值不同的新增敏感
# 信息须被拦（独立目录扫描，避免被 [1/3] 的命中掩盖）。
mkdir -p "$TMP_JWT/lib/jwt"
make_fake_key 'UkVHUkVTU0lPTlRFU1RLRVlOT1RBTExXSElTVEVERU5WYWx1ZTEyMzQ1Njc4OTAt' \
  > "$TMP_JWT/lib/jwt/jwt_test.go"
rc=0; gitleaks_rc "$TMP_JWT" || rc=$?
if [ "$rc" -ne 42 ]; then
  echo "verify-secret-scan: FAIL [2/3] expected exit 42 (secret under lib/jwt/jwt_test.go blocked), got $rc" >&2
  exit 1
fi
echo "verify-secret-scan: [2/3] new secret under lib/jwt/jwt_test.go blocked — OK"

# [3/3] 原被豁免的打包前端目录 resources/web/ 下、值不同的新增敏感信息须被拦
# （独立目录扫描，防止目录级豁免重新出现而漏报）。
mkdir -p "$TMP_WEB/resources/web"
make_fake_key 'UkVTT1VSQ0VTVEVTV0VCUEFUSFNFQ1JFVFROVElOU0lERUxZT1VUQUxMTUlUVEVE' \
  > "$TMP_WEB/resources/web/app.js"
rc=0; gitleaks_rc "$TMP_WEB" || rc=$?
if [ "$rc" -ne 42 ]; then
  echo "verify-secret-scan: FAIL [3/3] expected exit 42 (secret under resources/web/ blocked), got $rc" >&2
  exit 1
fi
echo "verify-secret-scan: [3/3] new secret under resources/web/ blocked — OK"