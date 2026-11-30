#!/usr/bin/env bash
# 管理台浏览器 smoke —— 轻量、无 Playwright/CI 常驻依赖。
#
# 做法：本地起一个只读反向代理（scripts/browser-smoke-proxy.py）注入
# Basic Auth，再用 Chrome headless 逐 hash 路由 --dump-dom，检查：
#   1. React 真的挂载了（#root 非空）
#   2. 每个页面有预期标记
#   3. 概览的静默失效命中元素存在
#   4. 没有 Uncaught / TypeError / ReferenceError
#
# 用法：
#   CBP_ADMIN_PASS='...' bash scripts/browser-smoke.sh
#   CBP_BASE_URL=https://workbuddy.sepic.space CBP_ADMIN_PASS='...' bash scripts/browser-smoke.sh
#   CBP_SKIP_AUTH=1 bash scripts/browser-smoke.sh          # 本地管理台没设密码时
#   CBP_SMOKE_SCREENSHOTS=1 ...                            # 额外保存截图
#
# 环境变量：
#   CBP_BASE_URL        默认 http://127.0.0.1:32126
#   CBP_ADMIN_USER      默认 admin
#   CBP_ADMIN_PASS      必填（除非 CBP_SKIP_AUTH=1）
#   CBP_SMOKE_DIR       产物目录，默认 $HOME/.cache/cbp-browser-smoke/<时间戳>
#   CHROME              Chrome/Chromium 可执行文件
#   CBP_SMOKE_TIMEOUT   每个页面的虚拟时间预算（毫秒），默认 12000
#
# 退出码：0 全过；1 有失败；2 配置错误。

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROXY_SCRIPT="$ROOT/scripts/browser-smoke-proxy.py"

BASE_URL="${CBP_BASE_URL:-http://127.0.0.1:32126}"
BASE_URL="${BASE_URL%/}"
ADMIN_USER="${CBP_ADMIN_USER:-admin}"
TIMEOUT_MS="${CBP_SMOKE_TIMEOUT:-12000}"
STAMP="$(date +%Y%m%dT%H%M%SZ)"
ART="${CBP_SMOKE_DIR:-$HOME/.cache/cbp-browser-smoke/$STAMP}"

if [[ "${1:-}" == "--help" || "${1:-}" == "-h" ]]; then
  sed -n '2,30p' "$0" | sed 's/^# \{0,1\}//'
  exit 0
fi

if [[ ! -f "$PROXY_SCRIPT" ]]; then
  echo "缺少 $PROXY_SCRIPT" >&2
  exit 2
fi

if [[ "${CBP_SKIP_AUTH:-}" != "1" && -z "${CBP_ADMIN_PASS:-}" ]]; then
  echo "请设置 CBP_ADMIN_PASS（本地无密码时用 CBP_SKIP_AUTH=1）" >&2
  exit 2
fi

CHROME="${CHROME:-}"
if [[ -z "$CHROME" ]]; then
  for candidate in google-chrome google-chrome-stable chromium chromium-browser; do
    if command -v "$candidate" >/dev/null 2>&1; then
      CHROME="$(command -v "$candidate")"
      break
    fi
  done
fi
if [[ -z "$CHROME" ]]; then
  echo "找不到 Chrome/Chromium；用 CHROME=/path/to/chrome 指定" >&2
  exit 2
fi

mkdir -p "$ART"
PORT_FILE="$ART/proxy.port"
PROXY_LOG="$ART/proxy.log"

cleanup() {
  if [[ -n "${PROXY_PID:-}" ]]; then
    kill "$PROXY_PID" 2>/dev/null || true
    wait "$PROXY_PID" 2>/dev/null || true
  fi
}
trap cleanup EXIT

CBP_TARGET="$BASE_URL" \
CBP_ADMIN_USER="$ADMIN_USER" \
CBP_ADMIN_PASS="${CBP_ADMIN_PASS:-}" \
CBP_SKIP_AUTH="${CBP_SKIP_AUTH:-0}" \
CBP_PROXY_PORT=0 \
python3 "$PROXY_SCRIPT" >"$PORT_FILE" 2>"$PROXY_LOG" &
PROXY_PID=$!

PROXY_ADDR=""
for _ in $(seq 1 100); do
  if [[ -s "$PORT_FILE" ]]; then
    PROXY_ADDR="$(head -n1 "$PORT_FILE")"
    break
  fi
  sleep 0.1
done
if [[ -z "$PROXY_ADDR" ]]; then
  echo "代理没有启动起来：" >&2
  cat "$PROXY_LOG" >&2 || true
  exit 2
fi
PROXY_PORT="${PROXY_ADDR##*:}"
PROXY_URL="http://127.0.0.1:$PROXY_PORT"

READY=0
for _ in $(seq 1 100); do
  code="$(curl -s -o /dev/null -w '%{http_code}' "$PROXY_URL/direct-admin/" || true)"
  if [[ "$code" == "200" ]]; then
    READY=1
    break
  fi
  sleep 0.1
done
if [[ "$READY" != "1" ]]; then
  echo "代理已启动，但管理台返回 $code（检查 CBP_BASE_URL / 认证）" >&2
  cat "$PROXY_LOG" >&2 || true
  exit 2
fi

echo "browser smoke"
echo "  target : $BASE_URL"
echo "  chrome : $CHROME"
echo "  proxy  : $PROXY_URL"
echo "  output : $ART"
echo

# tab|必需标记（用 | 分隔多个，全部必须命中）|额外检查
CASES=(
  "overview|统计总览|1h 峰值|ovInvariantHits"
  "accounts|账号池与授权"
  "checkin|自动签到与错峰调度"
  "client-config|客户端接入与 API Key"
  "models|模型编目与跨区路由|会话标题改写路由|上游模型回显对照"
  "system-prompt|System Prompt 开发者面板|system 预览（不发请求）|试算档位"
  "usage|请求明细|单次 Credit|分词器比例"
  "invariants|静默失效体检|近 24h"
  "tok|分词器指纹基线|词表身份鉴定"
)

PASS=0
FAIL=0
FAILED_TABS=()

for case in "${CASES[@]}"; do
  IFS='|' read -r -a parts <<<"$case"
  tab="${parts[0]}"
  dom="$ART/$tab.html"
  err="$ART/$tab.err"
  url="$PROXY_URL/direct-admin/#$tab"

  "$CHROME" \
    --headless=new \
    --no-sandbox \
    --disable-gpu \
    --disable-dev-shm-usage \
    --hide-scrollbars \
    --no-first-run \
    --no-default-browser-check \
    --user-data-dir="$ART/profile-$tab" \
    --virtual-time-budget="$TIMEOUT_MS" \
    --run-all-compositor-stages-before-draw \
    --dump-dom "$url" >"$dom" 2>"$err" || true

  missing=()
  if ! grep -q 'id="root"' "$dom" 2>/dev/null; then
    missing+=("#root")
  fi
  # 页面标记：从第二个字段开始
  for marker in "${parts[@]:1}"; do
    if ! grep -Fq "$marker" "$dom" 2>/dev/null; then
      missing+=("$marker")
    fi
  done

  js_errors="$(grep -E 'Uncaught|TypeError|ReferenceError' "$err" 2>/dev/null | grep -v -i 'favicon' | head -n3 || true)"

  if [[ ${#missing[@]} -eq 0 && -z "$js_errors" ]]; then
    echo "PASS  $tab"
    PASS=$((PASS + 1))
  else
    echo "FAIL  $tab"
    if [[ ${#missing[@]} -gt 0 ]]; then
      echo "      missing: ${missing[*]}"
    fi
    if [[ -n "$js_errors" ]]; then
      echo "      js: $js_errors"
    fi
    FAIL=$((FAIL + 1))
    FAILED_TABS+=("$tab")
  fi

  if [[ "${CBP_SMOKE_SCREENSHOTS:-0}" == "1" ]]; then
    "$CHROME" \
      --headless=new \
      --no-sandbox \
      --disable-gpu \
      --disable-dev-shm-usage \
      --hide-scrollbars \
      --no-first-run \
      --no-default-browser-check \
      --user-data-dir="$ART/profile-$tab-shot" \
      --virtual-time-budget="$TIMEOUT_MS" \
      --window-size=1440,2400 \
      --screenshot="$ART/$tab.png" \
      "$url" >/dev/null 2>>"$err" || true
  fi
done

echo
if [[ "$FAIL" -eq 0 ]]; then
  echo "PASS：$PASS/$((PASS + FAIL)) 个页面全部通过（产物：$ART）"
  exit 0
fi
echo "FAIL：$PASS 通过 / $FAIL 失败（${FAILED_TABS[*]}）；产物：$ART" >&2
exit 1
