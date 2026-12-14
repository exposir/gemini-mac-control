<div align="center">

# gemini-mac-control

**Ultra-lightweight, zero-dependency Go native MCP bridge for Gemini on macOS.**

[![Release](https://img.shields.io/github/v/release/exposir/gemini-mac-control?style=flat-square)](https://github.com/exposir/gemini-mac-control/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/exposir/gemini-mac-control/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/exposir/gemini-mac-control/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![Dependencies](https://img.shields.io/badge/dependencies-0-2ea44f?style=flat-square)](go.mod)
[![macOS](https://img.shields.io/badge/platform-macOS%20arm64%20%7C%20amd64-000000?style=flat-square&logo=apple)](https://github.com/exposir/gemini-mac-control/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue?style=flat-square)](LICENSE)

**English** · [简体中文](README_zh.md) · [Agent Install Contract (`AGENTS.md`)](AGENTS.md)

</div>

`gemini-mac-control` connects sandboxed AI desktop clients (**Gemini for macOS**, Claude Desktop, Cursor, Codex, etc.) to your live macOS user session over a private `0600` Unix domain socket backed by a `launchd` daemon.

Give your agent direct, low-latency access to `/bin/zsh`, Homebrew, Docker/OrbStack, Git/SSH, AppleScript, Chrome/browser automation, screenshots, and other local stdio MCP servers — all in a single **~3.6 MB Go binary with zero external dependencies**.

<p align="center">
  <img src="assets/architecture.svg" alt="gemini-mac-control architecture" width="860" />
</p>

## One-Prompt Agent Setup

Just copy and paste this prompt into **Gemini, Claude Code, Codex, or Cursor** on your Mac — it will install, start the `launchd` daemon, register MCP, and run `doctor` automatically:

```text
Install and configure https://github.com/exposir/gemini-mac-control on my Mac.
Run:
curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/install.sh | bash -s -- --configure-gemini
Then run ~/.local/bin/gemini-mac-control doctor to verify health, and give me the exact one-time approval prompt for Gemini Desktop (v1.156+).
```

> Or simply paste the repository URL into any coding agent — [`AGENTS.md`](AGENTS.md) is bundled in the repo with the exact setup and verification protocol.

## One-Command Terminal Install

No Go toolchain or `git clone` required (downloads the prebuilt `arm64`/`amd64` GitHub Release binary, installs the `launchd` agent, configures `~/.gemini/config/mcp_config.json`, and runs `doctor`):

```bash
curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/install.sh | bash -s -- --configure-gemini
```

Prefer building from source (requires Go 1.22+)?

```bash
git clone https://github.com/exposir/gemini-mac-control.git
cd gemini-mac-control
./install.sh --configure-gemini
```

### One-Time Activation in Gemini for macOS (v1.156+)

Starting with **Gemini for macOS v1.156+**, Gemini Desktop requires a one-time user approval before caching local MCP tool schemas (`host_exec`, `host_job`) across restarts (note: `~/.local` is allowed by Gemini's default MCP sandbox, so no custom sandbox tweak is needed):

1. **Approve once in Customize → Connected Apps (recommended, works in any mode)**: Run `open "googlegemini://?target=customize"` (or click **More `…` → Customize → Connected Apps → Custom → Local MCP** in Gemini), enter Name `gemini-mac-control` and Command `/Users/<your-username>/.local/bin/gemini-mac-control mcp`, and click **Continue → Connect**.
   *(Alternative: switch the chat mode picker from `Carbon` to **Task Mode / Spark**, send `Call start_mcp_server to start local MCP server "gemini-mac-control" with command "/Users/<your-username>/.local/bin/gemini-mac-control" and args ["mcp"]`, and click **Allow** once.)*
2. **Using in new chats (avoiding built-in offline sandbox / cloud network popups)**: Once cached, tools persist across restarts (`gemini-mac-control doctor` shows `[OK] gemini_app: SwiftData tool schema cached`). In Gemini Desktop v1.156+, **start your message with `@gemini-mac-control`** whenever you want local CLI, network access (`brew`, `curl`, `git`, `docker`), or cross-folder file access — without `@gemini-mac-control`, Gemini only attaches its built-in offline `run_command` and may fall back to a cloud remote computer with a network confirmation prompt.

<details>
<summary>Optional: Ready-to-paste Gemini Desktop Skill template (Customize → Skills → Create)</summary>

- **Name**: `gemini-mac-control`
- **Description**: `Run macOS host CLI commands, check system/software updates, access network resources, automate browsers, manage containers, and read/write local project directories via the local gemini-mac-control MCP server (host_exec / host_job).`
- **Instructions**:

```markdown
# gemini-mac-control

Use the local `gemini-mac-control` MCP server (`host_exec` and `host_job`) for tasks that require macOS CLI tools, local network access, cross-directory code access, browser automation, or containers.

1. When asked to run local macOS commands, check software updates (`brew outdated`, `softwareupdate`), fetch URLs, or inspect/edit local repositories, call `gemini-mac-control`'s `host_exec` / `host_job` directly instead of the offline built-in command runner or remote cloud computer.
2. Pass multi-line scripts (`bash -s`, `python3 -`, `osascript -`) via the `stdin` parameter to avoid shell quoting issues.
3. Commands exceeding `promote_after` (default 20s) automatically promote to a background job; use `async: true` for dev servers/long builds and poll or stop them with `host_job` (`wait` / `status` / `list` / `kill`).
```

</details>

## Why `gemini-mac-control`?

| Dimension | `gemini-mac-control` | Heavy Remote Web Gateways |
| :--- | :--- | :--- |
| **Runtime & Footprint** | Single ~3.6 MB Go binary, **0 dependencies** | Python/Node runtime, venv, HTTP server, SQLite |
| **MCP Tool Surface** | **2 tools** (`host_exec` + `host_job`) — tiny prompt budget | 20–25+ overlapping tools |
| **Transport** | Private Unix Socket (`0600`), sub-millisecond overhead | Local HTTP proxy + OAuth + HTTPS tunnel |
| **Long Commands** | **20s Auto-Async Promotion** (beats 25s client MCP timeout) | Manual polling or 40–60s HTTP timeout |
| **Large Output Safety** | **Bounded 40% Head + 60% Tail** ring buffer (zero OOM) | Often buffers full output or drops trailing tracebacks |
| **macOS Native Control** | First-class TCC consolidation (Full Disk, AX, Screen) | Usually disabled or restricted to workspace sandbox |
| **Other Local MCPs** | Built-in long-lived stateful `proxy` mode | Heavy multi-server hub |

## Key Features

- **20-Second Auto-Async Promotion & Background Job Control**: Any synchronous `host_exec` call running longer than `20s` (configurable via `promote_after`) automatically promotes into a managed background job and returns a `job_id` + partial output — preventing client MCP timeouts on `brew install`, test suites, or builds. Use `async: true` to launch dev servers with no timeout, and control them with `host_job` (`list` / `status` / `wait` / `kill`) with full process-group (`Setpgid`) termination.
- **Bounded Head + Tail Streaming Buffer**: Output streams directly into a fixed-memory head + rolling tail ring buffer. Even if a runaway command dumps gigabytes, daemon memory stays flat and the final stack trace (last 60% of budget) is always preserved. Pass `strip_ansi: true` for clean, color-free logs.
- **Long-Lived Stateful MCP Proxy (`proxy`)**: Run any local stdio MCP server (`chrome-devtools`, `playwright`, `context7`, etc.) outside the client sandbox with full host environment and macOS TCC permissions via a single persistent process piped over the Unix socket.
- **Built-in `doctor` Diagnostics**: One command checks daemon liveness/version/job counts, `0700`/`0600` socket permissions, binary SHA-256, `codesign` identity, daemon-side macOS Full Disk Access (`macos_tcc`), `launchd` state, `mcp_config.json`, and `Gemini.app` SwiftData tool cache.
- **Apple Silicon Safe Updates**: `install.sh` always replaces binaries atomically (`mv -f`) to avoid macOS arm64 stale vnode code-signature `SIGKILL` crashes.

## MCP Tools Reference

| Tool | Key Arguments | Purpose |
| :--- | :--- | :--- |
| `host_exec` | `command` *(required)*, `cwd`, `stdin`, `timeout`, `login_shell`, `env`, `max_output_chars`, `strip_ansi`, `async`, `promote_after` | Execute commands on the macOS host via `/bin/zsh`. Pass multi-line scripts cleanly via `stdin`. |
| `host_job` | `action` (`list` \| `status` \| `wait` \| `kill`), `job_id`, `wait_seconds`, `max_output_chars`, `strip_ansi` | Inspect, wait on, or terminate managed background and auto-promoted jobs. |

## Proxy Any Local stdio MCP Out of the Sandbox

Wrap any stateful stdio MCP server in `~/.gemini/config/mcp_config.json`:

```json
{
  "mcpServers": {
    "gemini-mac-control": {
      "command": "/Users/<your-username>/.local/bin/gemini-mac-control",
      "args": ["mcp"],
      "trust": true
    },
    "chrome-devtools": {
      "command": "/Users/<your-username>/.local/bin/gemini-mac-control",
      "args": ["proxy", "npx", "-y", "chrome-devtools-mcp@latest"],
      "trust": true
    }
  }
}
```

## CLI Commands & macOS TCC Tips

```bash
~/.local/bin/gemini-mac-control ping      # Fast liveness check (PID, version, running/retained jobs)
~/.local/bin/gemini-mac-control doctor    # Full 9-point diagnostics (daemon, socket, codesign, TCC, launchd, Gemini.app)
curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/uninstall.sh | bash  # One-line uninstall (no clone needed)
```

### Keeping macOS TCC Permissions Across Rebuilds

To avoid macOS folder prompts and enable cross-directory, GUI, or screenshot access, add `~/.local/bin/gemini-mac-control` once under **System Settings → Privacy & Security** (**Full Disk Access**, plus **Accessibility** / **Screen & System Audio Recording** if needed).

On macOS, `install.sh` automatically signs the binary with any valid `Developer ID Application` or `Apple Development` certificate in your Keychain (preserving TCC grants across every future upgrade; set `GEMINI_MAC_CONTROL_SIGN_ID` to pick a specific identity, or `GEMINI_MAC_CONTROL_SIGN_ID="-"` for adhoc):

```bash
GEMINI_MAC_CONTROL_SIGN_ID="Your Local Cert" ./install.sh
```

## Security Model

`gemini-mac-control` is a **single-user trusted local bridge** intended for your own macOS developer workstation:

- The Unix socket lives at `~/.local/share/gemini-mac-control/daemon.sock` (`0600` file inside a `0700` directory) — inaccessible to other local users or the network.
- `sudo` still requires your macOS password.
- Because `host_exec` runs with your normal user privileges, stay mindful of indirect prompt injection when asking your AI agent to browse untrusted web pages.

## License

[MIT](LICENSE) © 2026 exposir
