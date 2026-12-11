#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
BIN_DIR="${GEMINI_MAC_CONTROL_BIN_DIR:-$HOME/.local/bin}"
BIN_PATH="$BIN_DIR/gemini-mac-control"
TMP_BIN="$BIN_DIR/gemini-mac-control.tmp.$$"
LABEL="${GEMINI_MAC_CONTROL_LABEL:-io.github.exposir.gemini-mac-control}"
PLIST_DST="$HOME/Library/LaunchAgents/$LABEL.plist"
STATE_DIR="$HOME/.local/share/gemini-mac-control"
SOCK_PATH="${GEMINI_MAC_CONTROL_SOCKET:-$STATE_DIR/daemon.sock}"
UID_NUM="$(id -u)"

trap 'rm -f "$TMP_BIN"' EXIT

mkdir -p "$BIN_DIR" "$HOME/Library/LaunchAgents" "$STATE_DIR"
chmod 700 "$STATE_DIR"

echo "==> Building $BIN_PATH"
(cd "$SCRIPT_DIR" && go vet ./... && go build -o "$TMP_BIN" .)
chmod +x "$TMP_BIN"

# Optional stable local codesign identity to preserve macOS TCC permissions across rebuilds
if [[ -n "${GEMINI_MAC_CONTROL_SIGN_ID:-}" ]]; then
  codesign --force --sign "$GEMINI_MAC_CONTROL_SIGN_ID" "$TMP_BIN"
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

launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
launchctl bootstrap "gui/$UID_NUM" "$PLIST_DST"
launchctl kickstart -k "gui/$UID_NUM/$LABEL"

for _ in $(seq 1 30); do
  if [ -S "$SOCK_PATH" ]; then
    break
  fi
  sleep 0.1
done

"$BIN_PATH" doctor

cat <<EOF

==> Add this to your MCP client config (e.g. ~/.gemini/config/mcp_config.json):
{
  "mcpServers": {
    "gemini-mac-control": {
      "command": "$BIN_PATH",
      "args": ["mcp"],
      "trust": true
    }
  }
}
EOF
