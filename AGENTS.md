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
   Confirm `daemon: running`, `socket: ... (0600)`, `launchd: ... (state = running)`, and `mcp_config: "gemini-mac-control" registered` are `[OK]`.
   - If `gemini_app` reports `[WARN] ... not yet approved in Gemini.app SwiftData`, that is expected on **Gemini for macOS v1.156+** prior to the user's first interactive approval.
3. **If rebuilding from source while already connected**:
   - Always use atomic `mv -f` (handled automatically by `./install.sh`) — never overwrite an active macOS arm64 binary with `cp -f`.
   - If restarting the daemon from inside `host_exec` itself, defer `launchctl kickstart -k` in background:
     ```bash
     nohup sh -c 'sleep 0.4 && launchctl kickstart -k gui/$(id -u)/io.github.exposir.gemini-mac-control' </dev/null >/dev/null 2>&1 &
     ```
4. **Tell the user the final one-time activation step for Gemini for macOS (v1.156+)**:
   - **Gemini Desktop v1.156+** no longer probes `mcp_config.json` servers unprompted on cold start; it caches tool schemas (`host_exec`, `host_job`) in SwiftData after a one-time interactive approval:
     - **Recommended (Customize UI — works regardless of chat mode)**: run `open "googlegemini://?target=customize"` (or click **More `…` → Customize** in the Gemini sidebar) → **Connected Apps** → **Custom** → **Local MCP**, set Name to `gemini-mac-control` and Command to `/Users/<username>/.local/bin/gemini-mac-control mcp`, check Full File Access, and click **Continue → Connect**.
     - **Alternative (in-chat card — requires Task Mode / Spark, not standard Carbon chat)**: paste `Call start_mcp_server to start local MCP server "gemini-mac-control" with command "/Users/<username>/.local/bin/gemini-mac-control" and args ["mcp"]`, and click **Allow** once.
   - Once approved, tools persist across restarts (`custom_local_mcp__gemini-mac-control*:host_exec` and `host_job`). In Gemini Desktop v1.156+, **start new chats with `@gemini-mac-control`** to force-mount local MCP tools and avoid falling back to the built-in offline `run_command` or cloud remote computer confirmation prompts.
   - Optionally grant Full Disk Access (plus Accessibility / Screen Recording if needed) to `~/.local/bin/gemini-mac-control` once in **System Settings → Privacy & Security**; `install.sh` automatically signs with any local `Apple Development` / `Developer ID Application` certificate when available so macOS preserves TCC grants across upgrades.
