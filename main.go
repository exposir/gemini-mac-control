package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	protocolVersion  = "2024-11-05"
	serverVersion    = "0.1.0"
	defaultTimeout   = 120
	maxTimeout       = 600
	defaultMaxOutput = 60000
	maxOutputLimit   = 200000
	installHint      = "run ./install.sh (or: gemini-mac-control daemon)"
)

// --- Daemon wire protocol ---

type daemonRequest struct {
	Ping           bool              `json:"ping,omitempty"`
	Command        string            `json:"command,omitempty"`
	Cwd            string            `json:"cwd,omitempty"`
	Stdin          *string           `json:"stdin,omitempty"`
	Timeout        int               `json:"timeout,omitempty"`
	LoginShell     bool              `json:"login_shell,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	MaxOutputChars int               `json:"max_output_chars,omitempty"`
	StripANSI      bool              `json:"strip_ansi,omitempty"`
	Async          bool              `json:"async,omitempty"`
	PromoteAfter   *int              `json:"promote_after,omitempty"`
	JobAction      string            `json:"job_action,omitempty"`
	JobID          string            `json:"job_id,omitempty"`
	WaitSeconds    int               `json:"wait_seconds,omitempty"`
	ProxyOpen      bool              `json:"proxy_open,omitempty"`
	ProxyArgs      []string          `json:"proxy_args,omitempty"`
}

type daemonResponse struct {
	OK           bool         `json:"ok"`
	Pong         bool         `json:"pong,omitempty"`
	PID          int          `json:"pid,omitempty"`
	Version      string       `json:"version,omitempty"`
	RunningJobs    int          `json:"running_jobs,omitempty"`
	RetainedJobs   int          `json:"retained_jobs,omitempty"`
	FullDiskAccess *bool        `json:"full_disk_access,omitempty"`
	Error          string       `json:"error,omitempty"`
	ExitCode     int          `json:"exit_code,omitempty"`
	TimedOut     bool         `json:"timed_out,omitempty"`
	Cwd          string       `json:"cwd,omitempty"`
	Command      string       `json:"command,omitempty"`
	Stdout       string       `json:"stdout,omitempty"`
	Stderr       string       `json:"stderr,omitempty"`
	JobID        string       `json:"job_id,omitempty"`
	JobStatus    string       `json:"job_status,omitempty"`
	Promoted     bool         `json:"promoted,omitempty"`
	ElapsedMs    int64        `json:"elapsed_ms,omitempty"`
	Jobs         []jobSummary `json:"jobs,omitempty"`
}

// --- JSON-RPC 2.0 MCP types ---

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func defaultSocketPath() string {
	if p := os.Getenv("GEMINI_MAC_CONTROL_SOCKET"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.Getenv("HOME")
	}
	return filepath.Join(home, ".local", "share", "gemini-mac-control", "daemon.sock")
}

func expandHome(p string) string {
	home, _ := os.UserHomeDir()
	if p == "" || p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func clampMaxChars(v int) int {
	if v <= 0 {
		return defaultMaxOutput
	}
	if v < 1000 {
		return 1000
	}
	if v > maxOutputLimit {
		return maxOutputLimit
	}
	return v
}

func buildHostEnv(extra map[string]string) []string {
	home, _ := os.UserHomeDir()
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	if home != "" {
		envMap["HOME"] = home
	}

	preferred := []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/usr/local/bin",
		"/usr/local/sbin",
		"/usr/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	}
	seen := make(map[string]bool)
	var merged []string
	addPath := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			merged = append(merged, p)
		}
	}
	for _, p := range preferred {
		addPath(p)
	}
	for _, p := range strings.Split(envMap["PATH"], ":") {
		addPath(p)
	}
	envMap["PATH"] = strings.Join(merged, ":")

	for k, v := range extra {
		envMap[k] = v
	}

	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

func truncateString(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	omitted := len(runes) - limit
	return fmt.Sprintf("%s\n...[truncated %d chars]", string(runes[:limit]), omitted)
}

// --- Daemon mode ---

func executeDaemonRequest(req daemonRequest) daemonResponse {
	if req.Ping {
		running, retained := defaultJobs.counts()
		return daemonResponse{
			OK:             true,
			Pong:           true,
			PID:            os.Getpid(),
			Version:        serverVersion,
			RunningJobs:    running,
			RetainedJobs:   retained,
			FullDiskAccess: probeFullDiskAccess(),
		}
	}
	if req.JobAction != "" {
		return defaultJobs.handleJobAction(req)
	}
	if strings.TrimSpace(req.Command) == "" {
		return daemonResponse{OK: false, Error: "Missing non-empty 'command'"}
	}

	cwd := expandHome(req.Cwd)
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return daemonResponse{OK: false, Error: fmt.Sprintf("Working directory does not exist: %s", cwd)}
	}

	maxChars := clampMaxChars(req.MaxOutputChars)

	var timeout int
	if req.Async {
		timeout = req.Timeout
		if timeout < 0 {
			timeout = 0
		}
		if timeout > maxTimeout {
			timeout = maxTimeout
		}
	} else {
		timeout = req.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		if timeout > maxTimeout {
			timeout = maxTimeout
		}
	}

	shellFlag := "-c"
	if req.LoginShell {
		shellFlag = "-lc"
	}

	cmd := exec.Command("/bin/zsh", shellFlag, req.Command)
	cmd.Dir = cwd
	cmd.Env = buildHostEnv(req.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 1500 * time.Millisecond

	if req.Stdin != nil {
		cmd.Stdin = strings.NewReader(*req.Stdin)
	}

	streamCap := defaultStreamCapBytes
	if maxChars*4 > streamCap {
		streamCap = maxChars * 4
	}
	stdoutBuf := newBoundedStream(streamCap)
	stderrBuf := newBoundedStream(streamCap)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	job, err := defaultJobs.startManagedJob(cmd, req.Command, cwd, stdoutBuf, stderrBuf, timeout)
	if err != nil {
		return daemonResponse{OK: false, Error: fmt.Sprintf("Failed to start command: %v", err)}
	}

	if req.Async {
		defaultJobs.register(job)
		return job.snapshot(maxChars, req.StripANSI)
	}

	promoteAfter := defaultPromoteAfter
	if req.PromoteAfter != nil {
		promoteAfter = *req.PromoteAfter
	}

	if promoteAfter > 0 && promoteAfter < timeout {
		timer := time.NewTimer(time.Duration(promoteAfter) * time.Second)
		defer timer.Stop()
		select {
		case <-job.doneCh:
			snap := job.snapshot(maxChars, req.StripANSI)
			snap.JobID = ""
			return snap
		case <-timer.C:
			defaultJobs.register(job)
			snap := job.snapshot(maxChars, req.StripANSI)
			snap.Promoted = true
			return snap
		}
	}

	<-job.doneCh
	snap := job.snapshot(maxChars, req.StripANSI)
	snap.JobID = ""
	return snap
}

func handleDaemonConn(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}

	var req daemonRequest
	if err := json.Unmarshal(line, &req); err != nil {
		_ = writeJSONLine(conn, daemonResponse{OK: false, Error: fmt.Sprintf("Invalid JSON: %v", err)})
		return
	}

	if req.ProxyOpen {
		handleProxyOpen(conn, reader, req)
		return
	}

	resp := executeDaemonRequest(req)
	if err := writeJSONLine(conn, resp); err != nil {
		_, _ = conn.Write([]byte(`{"ok":false,"error":"failed to marshal response"}` + "\n"))
	}
}

func runDaemon() int {
	sockPath := defaultSocketPath()
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", dir, err)
		return 1
	}
	_ = os.Chmod(dir, 0o700)
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s: %v\n", sockPath, err)
		return 1
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "chmod %s: %v\n", sockPath, err)
	}
	origStat, _ := os.Stat(sockPath)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		_ = ln.Close()
	}()

	fmt.Printf("gemini-mac-control-daemon v%s listening on %s (pid=%d)\n", serverVersion, sockPath, os.Getpid())

	for {
		conn, err := ln.Accept()
		if err != nil {
			break
		}
		go handleDaemonConn(conn)
	}

	if curStat, err := os.Stat(sockPath); err == nil && origStat != nil && os.SameFile(origStat, curStat) {
		_ = os.Remove(sockPath)
	}
	return 0
}

// --- Client helper ---

func sendToDaemon(req daemonRequest, timeoutSec int) (daemonResponse, error) {
	sockPath := defaultSocketPath()
	if _, err := os.Stat(sockPath); err != nil {
		return daemonResponse{}, fmt.Errorf("gemini-mac-control daemon socket not found at %s. Start it on the host with: %s", sockPath, installHint)
	}

	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return daemonResponse{}, fmt.Errorf("cannot connect to gemini-mac-control daemon at %s (%v). Start it on the host with: %s", sockPath, err, installHint)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(time.Duration(timeoutSec+15) * time.Second))

	if err := writeJSONLine(conn, req); err != nil {
		return daemonResponse{}, err
	}

	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return daemonResponse{}, err
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return daemonResponse{}, errors.New("empty response from gemini-mac-control daemon")
	}

	var resp daemonResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return daemonResponse{}, err
	}
	return resp, nil
}

func runPing() int {
	resp, err := sendToDaemon(daemonRequest{Ping: true}, 5)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		return 1
	}
	if !resp.OK || !resp.Pong {
		fmt.Fprintf(os.Stderr, "FAIL: unexpected response: %+v\n", resp)
		return 1
	}
	fmt.Printf("OK: gemini-mac-control-daemon running (pid=%d, version=%s, jobs=%d/%d, socket=%s)\n",
		resp.PID, resp.Version, resp.RunningJobs, resp.RetainedJobs, defaultSocketPath())
	return 0
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "Usage: gemini-mac-control <daemon|mcp|proxy|ping|doctor>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "daemon":
		os.Exit(runDaemon())
	case "mcp":
		os.Exit(runMCP())
	case "proxy":
		os.Exit(runProxy(os.Args[2:]))
	case "ping":
		os.Exit(runPing())
	case "doctor":
		os.Exit(runDoctor())
	default:
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %s\nUsage: gemini-mac-control <daemon|mcp|proxy|ping|doctor>\n", os.Args[1])
		os.Exit(2)
	}
}
