<div align="center">

# gemini-mac-control

**超轻量、零依赖的 Go 原生 macOS MCP 宿主机控制桥。**

[![Release](https://img.shields.io/github/v/release/exposir/gemini-mac-control?style=flat-square)](https://github.com/exposir/gemini-mac-control/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/exposir/gemini-mac-control/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/exposir/gemini-mac-control/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![Dependencies](https://img.shields.io/badge/dependencies-0-2ea44f?style=flat-square)](go.mod)
[![macOS](https://img.shields.io/badge/platform-macOS%20arm64%20%7C%20amd64-000000?style=flat-square&logo=apple)](https://github.com/exposir/gemini-mac-control/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue?style=flat-square)](LICENSE)

[English](README.md) · **简体中文** · [Agent 自动安装契约 (`AGENTS.md`)](AGENTS.md)

</div>

`gemini-mac-control` 通过常驻 `launchd` 守护进程与私有 `0600` Unix Domain Socket，让 **Gemini macOS 客户端**（以及 Claude Desktop、Cursor、Codex 等任意本地 stdio MCP 客户端）突破内置沙箱限制，低延迟直连本机真实环境。

单个 **~3.6 MB 零外部依赖 Go 二进制**，直接打通 `/bin/zsh`、Homebrew、Docker/OrbStack、Git/SSH、AppleScript/GUI、Chrome 浏览器自动化、截屏，以及透传其他本地 stdio MCP 服务。

<p align="center">
  <img src="assets/architecture.svg" alt="gemini-mac-control 架构图" width="860" />
</p>

## 一条 Prompt 让 Agent 自动装好

直接把下面这段话发给你的 **Gemini / Claude Code / Codex / Cursor**，它会自动完成下载安装、启动 `launchd` 守护进程、写入 MCP 配置并执行 `doctor` 自检：

```text
请帮我在 Mac 上安装并配置 https://github.com/exposir/gemini-mac-control：
1. 执行：curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/install.sh | bash -s -- --configure-gemini
2. 运行 ~/.local/bin/gemini-mac-control doctor 检查守护进程与 MCP 注册状态
3. 完成后给我一条在 Gemini macOS 客户端（v1.156+）中完成首次授权激活的对话指令。
```

> 仓库内置了 [`AGENTS.md`](AGENTS.md)，直接把仓库链接丢给任意 Coding Agent 也能按标准流程一键完成安装和校验。

## 终端一行一键安装

无需安装 Go，也无需手动 `git clone`（自动下载对应 `arm64`/`amd64` Release 预编译包、启动 `launchd`、自动合并写入 `~/.gemini/config/mcp_config.json` 并跑 `doctor`）：

```bash
curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/install.sh | bash -s -- --configure-gemini
```

或者从源码编译安装（需 Go 1.22+）：

```bash
git clone https://github.com/exposir/gemini-mac-control.git
cd gemini-mac-control
./install.sh --configure-gemini
```

### Gemini macOS 客户端（v1.156+）首次激活说明

自 **Gemini for macOS v1.156+** 起，客户端移除了对 `mcp_config.json` 的冷启动静默探测，要求**首次交互授权一次**后才会把工具 schema（`host_exec`、`host_job`）持久化缓存至本机 SwiftData（客户端默认 MCP 沙盒已放行 `~/.local`，无需额外关闭沙盒）：

1. **在「自定义 → 关联应用」中完成一次性授权（最稳，不挑对话模式）**：终端运行 `open "googlegemini://?target=customize"`（或在客户端左边栏点 **`… 更多` → `自定义` → `关联应用` → `自定义` → `本地 MCP`**），填入名称 `gemini-mac-control`、命令 `/Users/<你的用户名>/.local/bin/gemini-mac-control mcp`，点击 **继续 → 勾选同意 → 关联**。
   *（备选：先将对话模式从普通 `Carbon` 切到 **Spark / 任务模式**，再发 `请调用 start_mcp_server 启动本地 MCP 服务 gemini-mac-control，命令为 /Users/<你的用户名>/.local/bin/gemini-mac-control，参数为 ["mcp"]` 并点一次「允许」——普通 `Carbon` 模式不注入 `start_mcp_server`。）*
2. **新对话调用方式（避免落回内置断网沙箱与云端联网弹窗）**：授权一次后重启客户端也会常驻生效（运行 `~/.local/bin/gemini-mac-control doctor` 会显示 `[OK] gemini_app: SwiftData tool schema cached`）。在 Gemini v1.156+ 中，新对话凡是需要本机 CLI、联网查询（`brew` / `curl` / `git` / `docker`）或跨目录读写，**首句直接输入 `@gemini-mac-control`** 即可 100% 强制挂载并零弹窗执行（不带 `@gemini-mac-control` 时，客户端不会注入自定义本地 MCP，模型会先撞内置断网 `run_command`，再退回 Google 云端虚拟机并弹出联网确认框）。

<details>
<summary>可选：直接可用的 Gemini 桌面端 Skill 模板（自定义 → 技能 → 创建）</summary>

- **名称**：`gemini-mac-control`
- **说明**：`使用本地 MCP 服务 gemini-mac-control（host_exec / host_job）在 macOS 宿主机执行命令行工具、查询系统与软件升级、访问网络资源、运行浏览器任务、操作 Docker/OrbStack 容器及读写本地项目目录。`
- **指令**：

```markdown
# gemini-mac-control

使用常驻 macOS 本地 MCP 服务 `gemini-mac-control` 执行本机命令与后台任务，用于需要完整 macOS 工具链、本地网络访问或跨目录读写的开发与运维场景。

1. 涉及 macOS 本机命令、软件与系统更新检查（如 `brew outdated`、`softwareupdate`）、本地网络请求、跨目录项目代码读写、浏览器或容器操作时，优先直接调用本地 MCP `gemini-mac-control` 的 `host_exec` 和 `host_job`，无需先在离线命令行环境试错，也无需切换到远端计算机。
2. 执行多行脚本（`bash -s`、`python3 -`、`osascript -`）时，通过 `stdin` 参数传入脚本内容，避免引号转义问题。
3. 同步命令超过 `promote_after`（默认 20 秒）会自动转为后台托管任务；耗时命令或常驻服务可直接传 `async: true`，并通过 `host_job`（`wait` / `status` / `list` / `kill`）查看进度或按进程组终止。
```

</details>

## 为什么选择 `gemini-mac-control`？

| 维度 | `gemini-mac-control` | 重型远程 Web 网关 |
| :--- | :--- | :--- |
| **体量与依赖** | 单一 ~3.6 MB Go 二进制，**0 外部依赖** | Python/Node 运行时 + venv + HTTP + SQLite |
| **MCP 工具面** | **仅 2 个工具**（`host_exec` + `host_job`），极省上下文 | 20–25+ 个细分工具，容易路由冲突 |
| **通信链路** | 私有 Unix Socket（`0600`），亚毫秒级延迟 | 本地 HTTP 代理 + OAuth + 公网隧道 |
| **慢命令处理** | **20s 自动转后台异步**（精准避开 25s 客户端超时） | 需手动轮询或易撞 HTTP 超时 |
| **大日志保护** | **有界 40% 头 + 60% 尾**环形缓冲（零 OOM、保报错栈） | 易撑高内存或截断末尾关键报错 |
| **macOS 原生操控** | TCC 权限统一收口（全盘 / 辅助功能 / 录屏） | 通常默认关闭且受工作区目录限制 |
| **其他本地 MCP** | 内置长连接有状态 `proxy` 直接出沙箱 | 需维护独立的多服务 Hub |

## 核心能力一览

- **20 秒慢命令自动升格 + 后台 Job 托管**：同步执行 `host_exec` 超过 `20s`（可通过 `promote_after` 调节）自动升格为后台托管 job 并返回 `job_id` 与当前日志，跑 `brew install`、全量测试或大型构建不再触发客户端超时；传 `async: true` 可直接托管无超时的本地 dev server，通过 `host_job`（`list` / `status` / `wait` / `kill`）随时查看日志或按进程组（`Setpgid`）一键干净收掉。
- **有界头尾流式缓冲 + ANSI 去噪**：输出边写边落入固定内存上限的头窗口 + 环形尾缓冲，即便命令吐出 GB 级日志也不会 OOM；超限时保留 40% 头部 + 60% 尾部，确保末尾 traceback 完整可见；支持 `strip_ansi: true` 清理颜色转义码。
- **长连接有状态 MCP 代理（`proxy`）**：在任意本地 stdio MCP（如 `chrome-devtools`、`playwright`）前套一层 `gemini-mac-control proxy`，即可通过宿主机 daemon 维持单一长生命周期进程，直接享受完整宿主机环境与 macOS TCC 权限。
- **一键诊断 `doctor` 与 Apple Silicon 原子替换**：`gemini-mac-control doctor` 一次性检查守护进程版本/PID/job 数、socket `0600`/`0700` 权限、二进制 SHA-256、签名证书、守护进程真实 Full Disk Access（`macos_tcc`）、`launchd` 运行态、`mcp_config.json` 与 `Gemini.app` SwiftData 工具缓存；安装脚本全程使用 `mv -f` 原子替换，彻底杜绝 macOS arm64 签名缓存导致的 `SIGKILL`。

## MCP 工具说明

| 工具 | 常用参数 | 用途 |
| :--- | :--- | :--- |
| `host_exec` | `command`（必填）、`cwd`、`stdin`、`timeout`、`login_shell`、`env`、`max_output_chars`、`strip_ansi`、`async`、`promote_after` | 在 macOS 宿主机通过 `/bin/zsh` 执行命令；多行脚本建议走 `stdin` 避免引号转义。 |
| `host_job` | `action`（`list` \| `status` \| `wait` \| `kill`）、`job_id`、`wait_seconds`、`max_output_chars`、`strip_ansi` | 查询、等待或按进程组终止后台/自动升格的托管任务。 |

## 透传其他本地 stdio MCP（`proxy`）

在 `~/.gemini/config/mcp_config.json` 中这样配置即可把其他有状态 MCP 一并带出沙箱：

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

## 常用 CLI 与 macOS TCC 权限提示

```bash
~/.local/bin/gemini-mac-control ping      # 快速验活（PID、版本、运行中/保留 job 数）
~/.local/bin/gemini-mac-control doctor    # 全链路 9 项健康诊断（含 TCC 与 Gemini.app 缓存）
curl -fsSL https://raw.githubusercontent.com/exposir/gemini-mac-control/main/uninstall.sh | bash  # 一行卸载（无需 clone 仓库）
```

如需跨目录免弹窗访问、GUI 操控或截屏，在 **系统设置 → 隐私与安全性** 中一次性将 `~/.local/bin/gemini-mac-control` 加入 **完全磁盘访问权限**（以及按需加入 **辅助功能** / **录屏与系统录音**）。`install.sh` 在 macOS 上会自动检测钥匙串里可用的 `Developer ID Application` 或 `Apple Development` 证书签名以永久保活 TCC 授权（也可手动指定证书，或设 `GEMINI_MAC_CONTROL_SIGN_ID="-"` 强制 adhoc）：

```bash
GEMINI_MAC_CONTROL_SIGN_ID="Your Local Cert" ./install.sh
```

## 安全说明

`gemini-mac-control` 面向**单用户可信本机开发工作站**：

- Unix Socket 位于 `~/.local/share/gemini-mac-control/daemon.sock`（目录 `0700`、文件 `0600`），仅当前本机用户可访问，不监听任何网络端口。
- `sudo` 仍需输入本机密码。
- 浏览外部不可信网页时，请注意防范网页内容中夹带的间接提示词注入。

## 开源协议

[MIT](LICENSE) © 2026 exposir
