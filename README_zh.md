# gemini-mac-control

[English](README.md) | **简体中文**

超轻量、**零外部依赖的 Go 原生 macOS MCP 宿主机控制桥**。通过私有 `launchd` 守护进程与 `0600` Unix Domain Socket，让 **Gemini macOS 客户端**（及任意本地 stdio MCP 客户端）绕过内置沙箱，低延迟操控本机终端、浏览器、AppleScript/GUI、Docker、Homebrew 与任意目录。

相比重型远程网关，它专为本机桌面客户端打造：**单一 Go 二进制、仅 2 个 MCP 工具、零 Python/Node 运行时依赖、极低上下文开销**。

## 核心特性

- **单一零依赖 Go 二进制**（仅 Go 1.22 标准库，~2 MB）：无 Python venv、无 Node 运行时、无 HTTP 代理层。
- **极简双工具面（`host_exec` + `host_job`）**：大幅节省每轮对话的 Tool Schema 上下文，避免与客户端内置文件工具路由冲突。
- **慢命令 20s 自动转后台异步（Auto-Async Promotion）**：长耗时构建、测试、安装超过 20 秒自动升格为后台托管 job 并返回 `job_id`，规避客户端 MCP 超时；配合 `host_job`（`list` / `status` / `wait` / `kill`）与进程组级清理（`SIGTERM` → `SIGKILL`），也适合直接托管本地 dev server（`async: true`）。
- **有界头尾流式缓冲 + ANSI 去噪**：大日志场景下严格限制守护进程内存（零 OOM 风险），超限时保留 40% 头部 + 60% 尾部，确保末尾报错栈不丢失，并支持 `strip_ansi` 去除颜色转义码。
- **长连接有状态 MCP 代理（`proxy`）**：通过 `gemini-mac-control proxy <cmd>` 把 `chrome-devtools`、`playwright` 等任意本机 stdio MCP 透传到无沙箱宿主机进程中运行。
- **macOS TCC 友好**：完全磁盘访问、辅助功能、录屏权限统一收口到单一二进制；安装脚本使用 `mv -f` 原子替换规避 Apple Silicon 签名缓存 `SIGKILL`，支持 `GEMINI_MAC_CONTROL_SIGN_ID` 稳定签名跨编译保活 TCC。

## 30 秒快速上手

环境要求：macOS + Go 1.22+。

```bash
git clone https://github.com/exposir/gemini-mac-control.git
cd gemini-mac-control
./install.sh
```

脚本会自动编译 `~/.local/bin/gemini-mac-control`、生成并启动 `launchd` 守护进程（`io.github.exposir.gemini-mac-control`）、执行 `doctor` 自检并打印可直接粘贴的 MCP 配置。

### 在 Gemini macOS 中注册

将以下配置加入 `~/.gemini/config/mcp_config.json`（替换 `<your-username>`）：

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

## 常用命令

```bash
gemini-mac-control ping      # 校验守护进程存活与当前 job 数量
gemini-mac-control doctor    # 一键诊断守护进程、socket 权限、二进制 SHA-256、签名与 launchd 状态
./uninstall.sh               # 卸载 LaunchAgent 并清理二进制与 socket
```

## 安全说明

`gemini-mac-control` 定位为**单用户可信本机通道**，权限等同于你本机的终端会话（socket 目录 `0700`、socket 文件 `0600`，`sudo` 仍需密码）。浏览不可信网页或外部文档时请注意防范间接提示词注入。

## 开源协议

[MIT](LICENSE)
