# gemini-mac-control

**English** | [简体中文](README_zh.md)

Ultra-lightweight, **zero-dependency Go** native MCP bridge that gives **Gemini for macOS** (and any local stdio MCP client) full unsandboxed control over your Mac via a private `launchd` daemon and Unix domain socket (`0600`).

Built for developers who want **lowest latency, zero Python/Node runtime overhead, and full macOS native control** (AppleScript, Chrome/browser automation, Docker, Homebrew, GUI, screenshots, cross-directory file ops) without a heavy 25-tool web gateway.

## Why gemini-mac-control?

- **Single zero-dependency Go binary** (Go 1.22 stdlib only, ~2 MB) — no Python venv, no Node runtime, no HTTP proxy, no SQLite.
- **Only 2 MCP tools (`host_exec` + `host_job`)** — minimal prompt/schema footprint, zero tool-routing confusion with your client's built-in tools.
- **20s Auto-Async Promotion** — slow commands (builds, `brew install`, test suites) automatically promote into managed background jobs before hitting client MCP timeouts, with `host_job` (`list` / `status` / `wait` / `kill`) and process-group cleanup (`SIGTERM` → `SIGKILL`).
- **Bounded Head + Tail Streaming Buffer** — caps daemon memory even on gigabyte logs while keeping both the start (40%) and end (60%, where stack traces live), with optional `strip_ansi`.
- **Long-Lived Stateful MCP Proxy (`proxy`)** — wrap any local stdio MCP server (`chrome-devtools`, `playwright`, etc.) with `gemini-mac-control proxy <cmd>` so it runs directly on the unsandboxed macOS host.
- **macOS TCC-Friendly** — consolidate Full Disk Access, Accessibility, and Screen Recording permissions onto a single binary, with atomic `mv -f` install and optional stable code-signing (`GEMINI_MAC_CONTROL_SIGN_ID`).

## Quickstart (30 seconds)

Requires macOS and Go 1.22+.

```bash
git clone https://github.com/exposir/gemini-mac-control.git
cd gemini-mac-control
./install.sh
```

`install.sh` builds `~/.local/bin/gemini-mac-control`, installs & starts the `launchd` LaunchAgent (`io.github.exposir.gemini-mac-control`), runs `gemini-mac-control doctor`, and prints the MCP config snippet.

### Register in Gemini for macOS

Add to `~/.gemini/config/mcp_config.json`:

```json
{
  "mcpServers": {
    "gemini-mac-control": {
      "command": "/Users/<your-username>/.local/bin/gemini-mac-control",
      "args": ["mcp"],
      "trust": true
    }
  }
}
```

Restart Gemini (or reconnect MCP) and you're ready.

## MCP Tools

| Tool | Description |
| :--- | :--- |
| `host_exec` | Run `/bin/zsh -c` (or `-lc`) on the macOS host. Supports `cwd`, `stdin` (for clean multi-line scripts), `timeout`, `env`, `max_output_chars`, `strip_ansi`, `async`, and `promote_after` (default `20`s). |
| `host_job` | Manage background / auto-promoted jobs: `action` in `list` \| `status` \| `wait` \| `kill`, with `job_id`, `wait_seconds`, `max_output_chars`, `strip_ansi`. |

## Wrapping Other Local stdio MCPs (`proxy`)

Run any stateful local stdio MCP server outside the client sandbox with full host environment and macOS TCC permissions:

```json
{
  "mcpServers": {
    "chrome-devtools": {
      "command": "/Users/<your-username>/.local/bin/gemini-mac-control",
      "args": ["proxy", "npx", "-y", "chrome-devtools-mcp@latest"],
      "trust": true
    }
  }
}
```

## CLI & Diagnostics

```bash
gemini-mac-control ping      # Quick daemon liveness & active job count
gemini-mac-control doctor    # Check daemon, socket 0600/0700 perms, binary SHA-256, codesign, launchd
./uninstall.sh               # Unload LaunchAgent and remove binary/socket
```

### Preserving macOS TCC Permissions Across Rebuilds

If you grant Full Disk Access / Accessibility / Screen Recording to `~/.local/bin/gemini-mac-control` in **System Settings → Privacy & Security**, set a stable local signing identity before rebuilding so macOS keeps your TCC grants intact:

```bash
GEMINI_MAC_CONTROL_SIGN_ID="Your Local Cert" ./install.sh
```

## Architecture

```text
Gemini / MCP Client (sandboxed)
   │  stdio JSON-RPC 2.0
   ▼
gemini-mac-control mcp  (or: gemini-mac-control proxy <cmd>)
   │  Unix Domain Socket (~/.local/share/gemini-mac-control/daemon.sock, 0600)
   ▼
gemini-mac-control daemon  (launchd LaunchAgent, unsandboxed macOS user session)
   ├── /bin/zsh -c/-lc  (Setpgid process group, bounded head+tail buffer, 20s auto-async jobs)
   └── long-lived proxied stdio MCP child processes
```

## Security Notice

`gemini-mac-control` is designed as a **trusted single-user local host bridge** with full user-session privileges (similar to your local terminal). The Unix socket is restricted to owner-only (`0600`) inside a `0700` directory, and `sudo` still requires your password. Be cautious of prompt injection when browsing untrusted web content.

## License

[MIT](LICENSE)
