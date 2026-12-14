package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	defaultLaunchAgentLabel = "io.github.exposir.gemini-mac-control"
	defaultMCPServerID      = "gemini-mac-control"
)

func launchAgentLabel() string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_MAC_CONTROL_LABEL")); v != "" {
		return v
	}
	return defaultLaunchAgentLabel
}

func defaultMCPConfigPath(home string) string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_MCP_CONFIG")); v != "" {
		return v
	}
	return filepath.Join(home, ".gemini", "config", "mcp_config.json")
}

func defaultGeminiAppStorePath(home string) string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_APP_MCP_STORE")); v != "" {
		return v
	}
	return filepath.Join(home, "Library", "Application Support", "com.google.GeminiMacOS", "Data", "custom-local-mcp-servers.store")
}

func defaultGeminiAppBundlePath() string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_APP_BUNDLE")); v != "" {
		return v
	}
	return "/Applications/Gemini.app"
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func checkMCPConfig(cfgPath, serverID string) {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Printf("[WARN] mcp_config: %s not found (run ./install.sh --configure-gemini)\n", cfgPath)
		} else {
			fmt.Printf("[WARN] mcp_config: cannot read %s (%v)\n", cfgPath, err)
		}
		return
	}
	var parsed struct {
		MCPServers map[string]struct {
			Command  string   `json:"command"`
			Args     []string `json:"args"`
			Disabled bool     `json:"disabled"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		fmt.Printf("[WARN] mcp_config: invalid JSON in %s (%v)\n", cfgPath, err)
		return
	}
	entry, ok := parsed.MCPServers[serverID]
	if !ok {
		fmt.Printf("[WARN] mcp_config: %q not registered in %s (run ./install.sh --configure-gemini)\n", serverID, cfgPath)
		return
	}
	if entry.Disabled {
		fmt.Printf("[WARN] mcp_config: %q is disabled in %s\n", serverID, cfgPath)
		return
	}
	if strings.TrimSpace(entry.Command) == "" {
		fmt.Printf("[WARN] mcp_config: %q has empty command in %s\n", serverID, cfgPath)
		return
	}
	if _, statErr := os.Stat(entry.Command); statErr != nil {
		fmt.Printf("[WARN] mcp_config: %q command missing on disk (%s)\n", serverID, entry.Command)
		return
	}
	fmt.Printf("[OK]   mcp_config: %q registered in %s -> %s\n", serverID, cfgPath, entry.Command)
}

func checkGeminiAppSwiftData(storePath, appPath, serverID, binPath string) {
	_, storeErr := os.Stat(storePath)
	_, appErr := os.Stat(appPath)
	if os.IsNotExist(storeErr) && os.IsNotExist(appErr) {
		return
	}
	if os.IsNotExist(storeErr) {
		fmt.Printf("[WARN] gemini_app: SwiftData store not initialized yet (%s)\n", storePath)
		printGeminiApprovalHint(serverID, binPath)
		return
	}
	sqliteBin := "/usr/bin/sqlite3"
	if _, err := os.Stat(sqliteBin); err != nil {
		if p, lookErr := exec.LookPath("sqlite3"); lookErr == nil {
			sqliteBin = p
		} else {
			return
		}
	}
	query := "SELECT ZID AS id, COALESCE(ZNAME, '') AS name, ZCOMMAND AS command, COALESCE(length(ZSUPPORTEDOPERATIONSDATA), 0) AS ops_len FROM ZPERSISTENTCUSTOMLOCALMCPSERVER WHERE COALESCE(ZISBUNDLED, 0) = 0 ORDER BY ops_len DESC, Z_PK DESC;"
	out, err := exec.Command(sqliteBin, "-init", "/dev/null", "-readonly", "-json", storePath, query).CombinedOutput()
	if err != nil {
		fmt.Printf("[WARN] gemini_app: failed to inspect SwiftData store (%v)\n", err)
		return
	}
	var rows []struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Command string `json:"command"`
		OpsLen  int    `json:"ops_len"`
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) > 0 {
		if jerr := json.Unmarshal(trimmed, &rows); jerr != nil {
			fmt.Printf("[WARN] gemini_app: unexpected sqlite output (%v)\n", jerr)
			return
		}
	}
	binBase := filepath.Base(binPath)
	emptyMatchID := ""
	for _, r := range rows {
		cmdExec := r.Command
		if fields := strings.Fields(r.Command); len(fields) > 0 {
			cmdExec = fields[0]
		}
		if r.ID == serverID || strings.HasPrefix(r.ID, serverID+"-") || r.Name == serverID || filepath.Base(cmdExec) == binBase {
			if r.OpsLen > 2 {
				fmt.Printf("[OK]   gemini_app: SwiftData tool schema cached (id=%s, schema_bytes=%d)\n", r.ID, r.OpsLen)
				return
			}
			if emptyMatchID == "" {
				emptyMatchID = r.ID
			}
		}
	}
	if emptyMatchID != "" {
		fmt.Printf("[WARN] gemini_app: %q exists in SwiftData with 0 cached tools (reconnect in Gemini > Customize > Connected Apps)\n", emptyMatchID)
		return
	}
	fmt.Printf("[WARN] gemini_app: %q not yet approved in Gemini.app SwiftData (0 tools on cold start in Gemini v1.156+)\n", serverID)
	printGeminiApprovalHint(serverID, binPath)
}

func printGeminiApprovalHint(serverID, binPath string) {
	fmt.Printf("       hint: run `open \"googlegemini://?target=customize\"` -> Connected Apps -> Custom -> Local MCP (command: \"%s mcp\")\n", binPath)
	fmt.Printf("             (or in a Task Mode / Spark chat, ask to call start_mcp_server for %q -> %q [\"mcp\"] and click Allow once)\n", serverID, binPath)
}

func probeFullDiskAccess() *bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	probeDir := filepath.Join(home, "Library", "Safari")
	if _, err := os.Stat(probeDir); err != nil {
		return nil
	}
	_, err = os.ReadDir(probeDir)
	if err == nil {
		v := true
		return &v
	}
	if os.IsPermission(err) {
		v := false
		return &v
	}
	return nil
}

func runDoctor() int {
	failed := false
	sockPath := defaultSocketPath()
	sockDir := filepath.Dir(sockPath)

	fmt.Printf("gemini-mac-control doctor (client v%s)\n", serverVersion)

	// 1. Daemon ping + version + jobs
	resp, err := sendToDaemon(daemonRequest{Ping: true}, 5)
	if err != nil || !resp.OK || !resp.Pong {
		fmt.Printf("[FAIL] daemon: unreachable (%v)\n", err)
		failed = true
	} else {
		ver := resp.Version
		if ver == "" {
			ver = "unknown"
		}
		status := "OK"
		if ver != serverVersion {
			status = "WARN"
		}
		fmt.Printf("[%s]   daemon: running pid=%d version=%s jobs=%d running / %d retained\n",
			status, resp.PID, ver, resp.RunningJobs, resp.RetainedJobs)
	}

	// 2. Socket & dir permissions
	if dirInfo, err := os.Stat(sockDir); err != nil {
		fmt.Printf("[FAIL] socket_dir: %s (%v)\n", sockDir, err)
		failed = true
	} else if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		fmt.Printf("[WARN] socket_dir: %s perm=%04o (expected 0700)\n", sockDir, perm)
	} else {
		fmt.Printf("[OK]   socket_dir: %s (0700)\n", sockDir)
	}

	if sockInfo, err := os.Stat(sockPath); err != nil {
		fmt.Printf("[FAIL] socket: %s (%v)\n", sockPath, err)
		failed = true
	} else if sockInfo.Mode()&os.ModeSocket == 0 {
		fmt.Printf("[FAIL] socket: %s is not a unix socket\n", sockPath)
		failed = true
	} else if perm := sockInfo.Mode().Perm(); perm != 0o600 {
		fmt.Printf("[WARN] socket: %s perm=%04o (expected 0600)\n", sockPath, perm)
	} else {
		fmt.Printf("[OK]   socket: %s (0600)\n", sockPath)
	}

	// 3. Binary & code signature
	home, _ := os.UserHomeDir()
	binPath := filepath.Join(home, ".local", "bin", "gemini-mac-control")
	if h, err := fileSHA256(binPath); err != nil {
		fmt.Printf("[WARN] binary: %s missing (%v)\n", binPath, err)
	} else {
		fmt.Printf("[OK]   binary: %s (%s)\n", binPath, h[:12])
		cmd := exec.Command("codesign", "-dvv", binPath)
		out, csErr := cmd.CombinedOutput()
		if csErr != nil {
			fmt.Printf("[WARN] codesign: unavailable (%v)\n", csErr)
		} else {
			sig := "signed"
			team := ""
			for _, line := range strings.Split(string(out), "\n") {
				t := strings.TrimSpace(line)
				if strings.HasPrefix(t, "Authority=") && sig == "signed" {
					sig = t
				} else if strings.HasPrefix(t, "Signature=") && sig == "signed" {
					sig = t
				} else if strings.HasPrefix(t, "TeamIdentifier=") && t != "TeamIdentifier=not set" {
					team = strings.TrimPrefix(t, "TeamIdentifier=")
				}
			}
			if team != "" {
				fmt.Printf("[OK]   codesign: %s (Team=%s)\n", sig, team)
			} else if sig == "Signature=adhoc" {
				fmt.Printf("[OK]   codesign: %s (tip: sign with a local Apple Development cert to preserve TCC across rebuilds)\n", sig)
			} else {
				fmt.Printf("[OK]   codesign: %s\n", sig)
			}
		}
	}

	// 3b. macOS Full Disk Access status as observed by the launchd daemon process itself
	if resp.OK && resp.FullDiskAccess != nil {
		if *resp.FullDiskAccess {
			fmt.Printf("[OK]   macos_tcc: Full Disk Access granted to daemon (%s)\n", binPath)
		} else {
			fmt.Printf("[WARN] macos_tcc: Full Disk Access not yet granted to %s (enable once in System Settings -> Privacy & Security -> Full Disk Access)\n", binPath)
		}
	}

	// 4. LaunchAgent status
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), launchAgentLabel())
	lcOut, lcErr := exec.Command("launchctl", "print", target).CombinedOutput()
	if lcErr != nil {
		fmt.Printf("[WARN] launchd: %s not loaded\n", target)
	} else {
		state := "loaded"
		for _, line := range strings.Split(string(lcOut), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "state = ") {
				state = t
				break
			}
		}
		fmt.Printf("[OK]   launchd: %s (%s)\n", target, state)
	}

	// 5. MCP client config (~/.gemini/config/mcp_config.json)
	checkMCPConfig(defaultMCPConfigPath(home), defaultMCPServerID)

	// 6. Gemini.app v1.156+ SwiftData persistent tool cache check
	checkGeminiAppSwiftData(defaultGeminiAppStorePath(home), defaultGeminiAppBundlePath(), defaultMCPServerID, binPath)

	if failed {
		return 1
	}
	return 0
}
