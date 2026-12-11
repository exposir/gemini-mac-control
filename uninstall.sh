#!/usr/bin/env bash
set -euo pipefail

BIN_DIR="${GEMINI_MAC_CONTROL_BIN_DIR:-$HOME/.local/bin}"
BIN_PATH="$BIN_DIR/gemini-mac-control"
LABEL="${GEMINI_MAC_CONTROL_LABEL:-io.github.exposir.gemini-mac-control}"
PLIST_DST="$HOME/Library/LaunchAgents/$LABEL.plist"
STATE_DIR="$HOME/.local/share/gemini-mac-control"
UID_NUM="$(id -u)"

launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
rm -f "$PLIST_DST" "$BIN_PATH" "$STATE_DIR/daemon.sock"
echo "Uninstalled $LABEL and removed $BIN_PATH"
