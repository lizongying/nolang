#!/bin/sh
# Nolang (no CLI) 一鍵安裝
#
#   curl -fsSL https://lizongying.github.io/nolang/install.sh | sh
#
# 可選環境變數：
#   NO_VERSION      版本，例如 0.4.28 / v0.4.28；預設 latest
#   NO_FLAVOR       embedded（預設，內置 LLVM）或 plain（純 Go，需系統 LLVM/clang）
#   NO_INSTALL_DIR  安裝目錄；預設 $HOME/.local/bin
#   NO_REPO         GitHub 倉庫；預設 lizongying/nolang
#   NOLANG_MIRRORS  下載失敗後重試的鏡像 base URL（逗號分隔）；
#                   覆寫內建預設，見下方 DEFAULT_MIRRORS

set -eu

REPO="${NO_REPO:-lizongying/nolang}"
VERSION="${NO_VERSION:-latest}"
FLAVOR="${NO_FLAVOR:-embedded}"
INSTALL_DIR="${NO_INSTALL_DIR:-$HOME/.local/bin}"

# 預設鏡像：與 src/envconfig/envconfig.go 的 NOLANG_MIRRORS 模板註解同一份清單。
# 拼接約定同 src/package/mirrors.go：<mirror>/<完整 origin URL>。
DEFAULT_MIRRORS='https://gh-proxy.com,https://ghproxy.net,https://gh.llkk.cc,https://ghfast.top,https://ghproxy.cfd,https://gh.ddlc.top,https://gh.xxooo.cf,https://gh.api.99988866.xyz,https://gh.moeyy.xyz,https://github.moeyy.xyz,https://gh-proxy.llycloud.com,https://hub.gitmirror.com,https://gitproxy.oywl.xyz,https://gh.zhaoyi.run'
MIRROR_LIST="${NOLANG_MIRRORS:-$DEFAULT_MIRRORS}"

# nohub 預設來源：同 src/cmd/no/hub_net.go 的 hubDefaultSource。
DEFAULT_NOHUB_SOURCES='https://lizongying.github.io/nohub'

say() { printf '%s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

command -v curl >/dev/null 2>&1 || die "需要 curl，請先安裝"

case "$FLAVOR" in
  embedded|plain) ;;
  *) die "NO_FLAVOR 必須是 embedded 或 plain" ;;
esac

# ── 平台偵測 ────────────────────────────────────────────────────────────
case "$(uname -s)" in
  Linux)                 OS=linux ;;
  Darwin)                OS=darwin ;;
  MINGW*|MSYS*|CYGWIN*)  OS=windows ;;
  *) die "不支援的作業系統: $(uname -s)" ;;
esac

case "$(uname -m)" in
  x86_64|amd64)  ARCH=amd64 ;;
  arm64|aarch64) ARCH=arm64 ;;
  *) die "不支援的架構: $(uname -m)" ;;
esac

if [ "$OS" = windows ]; then
  EXE=.exe
else
  EXE=
fi

# ── 解析版本 ────────────────────────────────────────────────────────────
# 走 releases/latest 的最終重定向網址取 tag，不打 releases API（匿名有速率限制）。
if [ "$VERSION" = latest ]; then
  LATEST_URL=$(curl -fsSL --retry 3 --connect-timeout 20 -o /dev/null -w '%{url_effective}' \
    "https://github.com/${REPO}/releases/latest") || die "無法取得 ${REPO} 的最新 release"
  TAG=${LATEST_URL##*/}
  case "$TAG" in
    v*) ;;
    *) die "無法從 ${LATEST_URL} 解析版本 tag" ;;
  esac
else
  TAG="v$(printf '%s' "$VERSION" | sed 's/^v*//')"
fi
VER=${TAG#v}
say "→ 安裝 no ${VER} (${OS}/${ARCH}, ${FLAVOR})"

# ── 組出 asset 網址 ─────────────────────────────────────────────────────
# release asset 命名（<tag> 為完整 tag，含前導 v，例如 v0.4.35）：
#   內置 LLVM: no-llvm-<os>-<arch>-<tag>[.exe]
#   純 Go:     no-<os>-<arch>-<tag>[.exe]
asset_url() {
  case "$1" in
    embedded) printf 'https://github.com/%s/releases/download/%s/no-llvm-%s-%s-%s%s' \
                "$REPO" "$TAG" "$OS" "$ARCH" "$TAG" "$EXE" ;;
    plain)    printf 'https://github.com/%s/releases/download/%s/no-%s-%s-%s%s' \
                "$REPO" "$TAG" "$OS" "$ARCH" "$TAG" "$EXE" ;;
  esac
}

TMP=$(mktemp "${TMPDIR:-/tmp}/no-install.XXXXXX") || die "無法建立暫存檔"
trap 'rm -f "$TMP"' EXIT HUP INT TERM

# 下載單一 URL 到 $TMP。成功回 0，失敗回非 0。
fetch_one() {
  curl -fL --retry 3 --connect-timeout 20 --max-time 3600 -o "$TMP" "$1"
}

# origin 直連失敗後，按 MIRROR_LIST 順序逐個前綴重試。
# 拼接同 src/package/mirrors.go：mirror base + "/" + 完整 origin URL。
# 只鏡像 github.com 資源；裸 host 補 https://、去掉尾端斜線。
fetch_asset() {
  origin=$1
  fetch_one "$origin" && return 0
  # 逗號或換行分隔；POSIX sh 用 tr 轉空白後做欄位分割。
  for mirror in $(printf '%s' "$MIRROR_LIST" | tr ',\n' '  '); do
    case "$mirror" in
      ''|*.) continue ;;                       # 空白或以點結尾的截斷項，略過
      *:*) base=$mirror ;;                     # 已有 scheme
      *)   base="https://$mirror" ;;           # 裸 host 補 scheme
    esac
    base=${base%/}                             # 去尾端斜線
    say "→ 鏡像重試 ${base}/..."
    fetch_one "$base/$origin" && return 0
  done
  return 1
}

URL=$(asset_url "$FLAVOR")
say "→ 下載 ${URL##*/}"
if ! fetch_asset "$URL"; then
  # 舊版（< v0.4.0）沒有內置 LLVM 產物；自動退回純 Go 版。
  if [ "$FLAVOR" != embedded ]; then
    die "下載失敗（含鏡像重試）: $URL"
  fi
  say "! 找不到內置 LLVM 版本，改試純 Go 版（需系統 LLVM/clang）"
  FLAVOR=plain
  URL=$(asset_url plain)
  say "→ 下載 ${URL##*/}"
  fetch_asset "$URL" || die "下載失敗（含鏡像重試）: $URL"
fi

[ -s "$TMP" ] || die "下載的檔案是空的"

# ── 安裝 ────────────────────────────────────────────────────────────────
mkdir -p "$INSTALL_DIR" || die "無法建立安裝目錄 $INSTALL_DIR"
DEST="$INSTALL_DIR/no$EXE"
mv -f "$TMP" "$DEST" || die "無法寫入 $DEST"
chmod 755 "$DEST" || die "無法設定執行權限 $DEST"
trap - EXIT HUP INT TERM

say "✓ 已安裝 $DEST"
"$DEST" version || die "安裝完成但無法執行 no version"

# ── 首次安裝：建立 ~/no/env 並寫入預設值 ─────────────────────────
# 用 `no env -w` 寫入，讓 envconfig 自動生成帶註解的模板並處理 $NOENV。
# 已有值（進程環境或設定檔）不覆蓋；舊版 no 沒有 env 子命令時安靜略過。
# 失敗只告警，不影響安裝。
set_env_default() {
  key=$1
  value=$2
  current=$("$DEST" env "$key" 2>/dev/null || true)
  if [ -z "$current" ]; then
    "$DEST" env -w "$key=$value" >/dev/null 2>&1 \
      || say "! 無法寫入 $key（可稍後用 no env -w 設定）"
  fi
}
set_env_default NOLANG_MIRRORS "$DEFAULT_MIRRORS"
set_env_default NOLANG_NOHUB_SOURCES "$DEFAULT_NOHUB_SOURCES"
if [ -f "${NOENV:-$HOME/no/env}" ]; then
  say "✓ 已準備 ${NOENV:-$HOME/no/env} 預設值（NOLANG_MIRRORS / NOLANG_NOHUB_SOURCES）"
fi

case ":$PATH:" in
  *":$INSTALL_DIR:"*) ;;
  *) say "! 請把 $INSTALL_DIR 加入 PATH：export PATH=\"$INSTALL_DIR:\$PATH\"" ;;
esac

say "! 編譯 .no 程式還需要 C 連結器：建議 no build -cc zig，或安裝 clang。"
