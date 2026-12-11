package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const defaultLaunchAgentLabel = "io.github.exposir.gemini-mac-control"

func launchAgentLabel() string {
	if v := strings.TrimSpace(os.Getenv("GEMINI_MAC_CONTROL_LABEL")); v != "" {
		return v
	}
	return defaultLaunchAgentLabel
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
		cmd := exec.Command("codesign", "-dv", binPath)
		out, csErr := cmd.CombinedOutput()
		if csErr != nil {
			fmt.Printf("[WARN] codesign: unavailable (%v)\n", csErr)
		} else {
			sig := "signed"
			for _, line := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(line, "Signature=") || strings.HasPrefix(line, "Authority=") {
					sig = strings.TrimSpace(line)
					break
				}
			}
			fmt.Printf("[OK]   codesign: %s\n", sig)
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

	if failed {
		return 1
	}
	return 0
}
