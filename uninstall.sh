#!/usr/bin/env bash
set -euo pipefail

SKIP_LAUNCHD=0
for arg in "$@"; do
  case "$arg" in
    --skip-launchd) SKIP_LAUNCHD=1 ;;
    -h|--help)
      cat <<HELP
Usage: ./uninstall.sh [--skip-launchd]

Options:
  --skip-launchd   Remove binary, plist & socket without invoking launchctl (useful in CI/tests)
HELP
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

BIN_DIR="${GEMINI_MAC_CONTROL_BIN_DIR:-$HOME/.local/bin}"
BIN_PATH="$BIN_DIR/gemini-mac-control"
LABEL="${GEMINI_MAC_CONTROL_LABEL:-io.github.exposir.gemini-mac-control}"
PLIST_DST="$HOME/Library/LaunchAgents/$LABEL.plist"
STATE_DIR="$HOME/.local/share/gemini-mac-control"
UID_NUM="$(id -u)"

if [[ "$SKIP_LAUNCHD" -eq 0 ]]; then
  launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
fi
rm -f "$PLIST_DST" "$BIN_PATH" "$STATE_DIR/daemon.sock"
echo "Uninstalled $LABEL and removed $BIN_PATH"
