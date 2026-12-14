#!/usr/bin/env bash
set -euo pipefail

CONFIGURE_GEMINI=0
SKIP_LAUNCHD=0
VERSION="${GEMINI_MAC_CONTROL_VERSION:-latest}"
REPO="${GEMINI_MAC_CONTROL_REPO:-exposir/gemini-mac-control}"

for arg in "$@"; do
  case "$arg" in
    --configure-gemini) CONFIGURE_GEMINI=1 ;;
    --skip-launchd) SKIP_LAUNCHD=1 ;;
    -h|--help)
      cat <<HELP
Usage: ./install.sh [--configure-gemini] [--skip-launchd]

Options:
  --configure-gemini   Safely merge gemini-mac-control into ~/.gemini/config/mcp_config.json
  --skip-launchd       Install binary & plist without bootstrapping launchctl (useful in CI/tests)
HELP
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

SCRIPT_DIR=""
if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
  SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fi

BIN_DIR="${GEMINI_MAC_CONTROL_BIN_DIR:-$HOME/.local/bin}"
BIN_PATH="$BIN_DIR/gemini-mac-control"
TMP_BIN="$BIN_DIR/gemini-mac-control.tmp.$$"
LABEL="${GEMINI_MAC_CONTROL_LABEL:-io.github.exposir.gemini-mac-control}"
PLIST_DST="$HOME/Library/LaunchAgents/$LABEL.plist"
STATE_DIR="$HOME/.local/share/gemini-mac-control"
SOCK_PATH="${GEMINI_MAC_CONTROL_SOCKET:-$STATE_DIR/daemon.sock}"
MCP_CONFIG="${GEMINI_MCP_CONFIG:-$HOME/.gemini/config/mcp_config.json}"
UID_NUM="$(id -u)"

trap 'rm -f "$TMP_BIN"' EXIT

mkdir -p "$BIN_DIR" "$HOME/Library/LaunchAgents" "$STATE_DIR"
chmod 700 "$STATE_DIR"

if [[ -n "$SCRIPT_DIR" && -f "$SCRIPT_DIR/go.mod" ]]; then
  echo "==> Building $BIN_PATH from local source"
  (cd "$SCRIPT_DIR" && go vet ./... && go build -ldflags="-s -w" -o "$TMP_BIN" .)
else
  ARCH="$(uname -m)"
  case "$ARCH" in
    arm64|aarch64) GOARCH="arm64" ;;
    x86_64|amd64)  GOARCH="amd64" ;;
    *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
  esac
  if [[ "$VERSION" == "latest" ]]; then
    VERSION="$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | python3 -c 'import sys,json; print(json.load(sys.stdin)["tag_name"])')"
  fi
  TARBALL="gemini-mac-control_${VERSION}_darwin_${GOARCH}.tar.gz"
  URL="https://github.com/$REPO/releases/download/$VERSION/$TARBALL"
  echo "==> Downloading $URL"
  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "$TMP_BIN" "$TMP_DIR"' EXIT
  curl -fsSL "$URL" -o "$TMP_DIR/$TARBALL"
  tar -xzf "$TMP_DIR/$TARBALL" -C "$TMP_DIR"
  mv "$TMP_DIR/gemini-mac-control" "$TMP_BIN"
fi

chmod +x "$TMP_BIN"

# Prefer a stable local Apple Developer signing identity (preserves macOS TCC grants across rebuilds
# and avoids adhoc Gatekeeper cold-scan delays). Set GEMINI_MAC_CONTROL_SIGN_ID="-" to force adhoc.
SIGN_ID="${GEMINI_MAC_CONTROL_SIGN_ID:-}"
if [[ -z "$SIGN_ID" && "$SKIP_LAUNCHD" -eq 0 && "$(uname -s)" == "Darwin" ]]; then
  SIGN_ID="$(security find-identity -v -p codesigning 2>/dev/null \
    | awk -F'"' '/"(Developer ID Application|Apple Development):/{print $2; exit}')"
fi
if [[ -n "$SIGN_ID" && "$SIGN_ID" != "-" ]]; then
  if codesign --force --identifier "$LABEL" --sign "$SIGN_ID" "$TMP_BIN" 2>/dev/null; then
    echo "==> Signed binary with $SIGN_ID (stable TCC identity)"
  else
    echo "==> Warning: signing with '$SIGN_ID' failed; falling back to adhoc signature" >&2
    codesign --force --identifier "$LABEL" --sign - "$TMP_BIN" 2>/dev/null || true
  fi
else
  codesign --force --identifier "$LABEL" --sign - "$TMP_BIN" 2>/dev/null || true
fi

# Atomic replace avoids macOS arm64 stale vnode code-signature cache (SIGKILL)
mv -f "$TMP_BIN" "$BIN_PATH"

cat > "$PLIST_DST" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN_PATH</string>
    <string>daemon</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>$HOME</string>
    <key>PATH</key>
    <string>$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>$STATE_DIR/daemon.log</string>
  <key>StandardErrorPath</key>
  <string>$STATE_DIR/daemon.err.log</string>
</dict>
</plist>
PLIST

if [[ "$CONFIGURE_GEMINI" -eq 1 ]]; then
  mkdir -p "$(dirname "$MCP_CONFIG")"
  python3 - "$MCP_CONFIG" "$BIN_PATH" <<'PY'
import json, shutil, sys
from pathlib import Path

cfg_path = Path(sys.argv[1])
bin_path = sys.argv[2]
target_path = cfg_path.resolve() if cfg_path.is_symlink() else cfg_path

data = {}
if target_path.exists() and target_path.read_text(encoding="utf-8").strip():
    shutil.copy2(target_path, str(cfg_path) + ".bak")
    data = json.loads(target_path.read_text(encoding="utf-8"))

if not isinstance(data, dict):
    data = {}
servers = data.setdefault("mcpServers", {})
servers["gemini-mac-control"] = {
    "command": bin_path,
    "args": ["mcp"],
    "description": "Execute macOS host commands and manage background jobs outside the sandbox",
    "trust": True,
}
target_path.parent.mkdir(parents=True, exist_ok=True)
target_path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
print(f"==> Updated {cfg_path} (registered gemini-mac-control -> {bin_path})")
PY
fi

if [[ "$SKIP_LAUNCHD" -eq 0 ]]; then
  launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  for _ in $(seq 1 20); do
    if ! launchctl print "gui/$UID_NUM/$LABEL" >/dev/null 2>&1; then
      break
    fi
    sleep 0.1
  done
  launchctl bootstrap "gui/$UID_NUM" "$PLIST_DST"
  launchctl kickstart -k "gui/$UID_NUM/$LABEL"

  for _ in $(seq 1 30); do
    if [ -S "$SOCK_PATH" ]; then
      break
    fi
    sleep 0.1
  done
  "$BIN_PATH" doctor
fi

if [[ "$CONFIGURE_GEMINI" -eq 0 ]]; then
  cat <<EOF

==> Add this to your MCP client config (e.g. $MCP_CONFIG), or re-run with --configure-gemini:
{
  "mcpServers": {
    "gemini-mac-control": {
      "command": "$BIN_PATH",
      "args": ["mcp"],
      "description": "Execute macOS host commands and manage background jobs outside the sandbox",
      "trust": true
    }
  }
}
EOF
fi

cat <<EOF

==> Gemini for macOS (v1.156+) one-time activation:
    Gemini Desktop requires a one-time approval before caching local MCP tools across restarts:
    1) Run: open "googlegemini://?target=customize"
       Then click Connected Apps -> Custom -> Local MCP, enter Name "gemini-mac-control" and Command "$BIN_PATH mcp", and click Connect.
       (Or in a Task Mode / Spark chat, send: Call start_mcp_server for "gemini-mac-control" with command "$BIN_PATH" and args ["mcp"], then click Allow.)
    2) In new Gemini chats, use Task Mode (Spark) or mention @gemini-mac-control to invoke host_exec / host_job.
EOF
