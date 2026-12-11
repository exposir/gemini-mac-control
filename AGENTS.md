# AGENTS.md — gemini-mac-control

If a user asks you to install, configure, or verify `gemini-mac-control` on macOS, follow these exact steps:

1. **Install & bootstrap daemon + Gemini MCP config in one command**:
   - From a local checkout:
     ```bash
     ./install.sh --configure-gemini
     ```
   - Or directly from GitHub Release (no Go required):
     ```bash
     curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/install.sh | bash -s -- --configure-gemini
     ```
2. **Verify health**:
   ```bash
   ~/.local/bin/gemini-mac-control doctor
   ```
   Confirm `daemon: running`, `socket: ... (0600)`, and `launchd: ... (state = running)` are all `[OK]`.
3. **If rebuilding from source while already connected**:
   - Always use atomic `mv -f` (handled automatically by `./install.sh`) — never overwrite an active macOS arm64 binary with `cp -f`.
   - If restarting the daemon from inside `host_exec` itself, defer `launchctl kickstart -k` in background:
     ```bash
     nohup sh -c 'sleep 0.4 && launchctl kickstart -k gui/$(id -u)/io.github.exposir.gemini-mac-control' </dev/null >/dev/null 2>&1 &
     ```
4. **Tell the user the final step**:
   - Restart Gemini (or reconnect MCP) so `host_exec` and `host_job` load.
   - Optionally grant Full Disk Access / Accessibility / Screen Recording to `~/.local/bin/gemini-mac-control` in **System Settings → Privacy & Security** if GUI/browser/cross-directory control is desired.
