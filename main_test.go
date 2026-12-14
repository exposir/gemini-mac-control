package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "daemon", "mcp", "proxy", "ping", "doctor":
			main()
			return
		}
	}
	os.Exit(m.Run())
}

// sharedTestBinary returns the running test executable (which dispatches CLI subcommands to main()
// via TestMain). Reusing the already-running test binary avoids redundant `go build` subprocesses,
// eliminates macOS amfid/syspolicyd first-exec cold-scan timeouts on throwaway /tmp binaries, and
// preserves `-race` instrumentation across daemon/mcp/proxy/doctor subprocess tests.
func sharedTestBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	if realExe, err := filepath.EvalSymlinks(exe); err == nil {
		return realExe
	}
	return exe
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	// macOS sockaddr_un.sun_path is limited to 104 bytes; t.TempDir() under /var/folders can exceed it.
	dir, err := os.MkdirTemp("/tmp", "hs-")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestBuildHostEnv(t *testing.T) {
	env := buildHostEnv(map[string]string{
		"FOO_TEST_VAR": "bar123",
		"EMPTY_VAR":    "",
	})
	kv := make(map[string]string, len(env))
	for _, entry := range env {
		if i := strings.IndexByte(entry, '='); i > 0 {
			kv[entry[:i]] = entry[i+1:]
		}
	}
	if kv["FOO_TEST_VAR"] != "bar123" {
		t.Fatalf("expected FOO_TEST_VAR=bar123, got %q", kv["FOO_TEST_VAR"])
	}
	if _, ok := kv["EMPTY_VAR"]; !ok {
		t.Fatal("expected EMPTY_VAR to be present")
	}
	if !strings.Contains(kv["PATH"], "/opt/homebrew/bin") {
		t.Fatalf("expected /opt/homebrew/bin in PATH, got %q", kv["PATH"])
	}
	seen := make(map[string]bool)
	for _, p := range strings.Split(kv["PATH"], ":") {
		if seen[p] {
			t.Fatalf("duplicate PATH entry %q in %q", p, kv["PATH"])
		}
		seen[p] = true
	}
	if kv["HOME"] == "" {
		t.Fatal("expected non-empty HOME")
	}
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no user home dir")
	}
	if got := expandHome(""); got != home {
		t.Fatalf("expandHome(\"\") = %q, want %q", got, home)
	}
	if got := expandHome("~"); got != home {
		t.Fatalf("expandHome(\"~\") = %q, want %q", got, home)
	}
	if got := expandHome("~/Downloads"); got != filepath.Join(home, "Downloads") {
		t.Fatalf("expandHome(\"~/Downloads\") = %q", got)
	}
	if got := expandHome("/tmp"); got != "/tmp" {
		t.Fatalf("expandHome(\"/tmp\") = %q, want /tmp", got)
	}
}

func TestTruncateStringUTF8(t *testing.T) {
	s := "你好世界测试字符串"
	got := truncateString(s, 4)
	if !strings.HasPrefix(got, "你好世界\n...[truncated 5 chars]") {
		t.Fatalf("unexpected truncation: %q", got)
	}
	if truncateString(s, 20) != s {
		t.Fatalf("expected no truncation for short string")
	}
	if truncateString(s, 9) != s {
		t.Fatalf("expected no truncation at exact rune length")
	}
}

func TestParseHostExecArgs(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"valid_minimal", `{"command":"echo hi"}`, false},
		{"valid_full", `{"command":"cat","cwd":"/tmp","stdin":"abc","timeout":30,"login_shell":true,"env":{"A":"1"},"max_output_chars":2000}`, false},
		{"empty_raw", ``, true},
		{"not_object", `["echo"]`, true},
		{"missing_command", `{"cwd":"/tmp"}`, true},
		{"empty_command", `{"command":""}`, true},
		{"unknown_field", `{"command":"echo","nope":1}`, true},
		{"timeout_zero", `{"command":"echo","timeout":0}`, true},
		{"timeout_negative", `{"command":"echo","timeout":-5}`, true},
		{"timeout_too_large", `{"command":"echo","timeout":999}`, true},
		{"max_output_too_small", `{"command":"echo","max_output_chars":100}`, true},
		{"max_output_too_large", `{"command":"echo","max_output_chars":999999}`, true},
		{"invalid_env_type", `{"command":"echo","env":{"A":123}}`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseHostExecArgs(json.RawMessage(tc.raw))
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.raw)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.raw, err)
			}
		})
	}
}

func TestHandleMCPProtocol(t *testing.T) {
	res, err := handleMCP(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "initialize"})
	if err != nil {
		t.Fatalf("initialize error: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok || m["protocolVersion"] != protocolVersion {
		t.Fatalf("unexpected initialize result: %#v", res)
	}

	res, err = handleMCP(rpcRequest{JSONRPC: "2.0", Method: "notifications/initialized"})
	if err != nil || res != nil {
		t.Fatalf("expected nil/nil for notification, got %#v, %v", res, err)
	}

	res, err = handleMCP(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("2"), Method: "ping"})
	if err != nil || res == nil {
		t.Fatalf("expected empty object for ping, got %#v, %v", res, err)
	}

	res, err = handleMCP(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("3"), Method: "tools/list"})
	if err != nil {
		t.Fatalf("tools/list error: %v", err)
	}
	toolsMap := res.(map[string]any)
	tools := toolsMap["tools"].([]map[string]any)
	if len(tools) != 2 || tools[0]["name"] != "host_exec" || tools[1]["name"] != "host_job" {
		t.Fatalf("unexpected tools list: %#v", tools)
	}

	_, err = handleMCP(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("4"), Method: "unknown/method"})
	if err == nil || err.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %v", err)
	}

	_, err = handleMCP(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("5"), Method: ""})
	if err == nil || err.Code != -32600 {
		t.Fatalf("expected -32600 for empty method, got %v", err)
	}

	_, err = handleMCP(rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("6"),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"nonexistent_tool","arguments":{}}`),
	})
	if err == nil || err.Code != -32602 {
		t.Fatalf("expected -32602 for unknown tool, got %v", err)
	}
}

func TestExecuteDaemonRequest(t *testing.T) {
	resp := executeDaemonRequest(daemonRequest{Ping: true})
	if !resp.OK || !resp.Pong || resp.PID == 0 {
		t.Fatalf("unexpected ping response: %+v", resp)
	}

	resp = executeDaemonRequest(daemonRequest{Command: "   \t\n  "})
	if resp.OK {
		t.Fatalf("expected ok=false for whitespace command, got %+v", resp)
	}

	in := "hello-from-test\n"
	resp = executeDaemonRequest(daemonRequest{
		Command: "cat && pwd && echo ENV=$TEST_CUSTOM_KEY",
		Cwd:     "/tmp",
		Stdin:   &in,
		Env:     map[string]string{"TEST_CUSTOM_KEY": "val999"},
		Timeout: 10,
	})
	if !resp.OK || resp.ExitCode != 0 || resp.TimedOut {
		t.Fatalf("unexpected exec response: %+v", resp)
	}
	if !strings.Contains(resp.Stdout, "hello-from-test") ||
		!strings.Contains(resp.Stdout, "tmp") ||
		!strings.Contains(resp.Stdout, "ENV=val999") {
		t.Fatalf("unexpected stdout: %q", resp.Stdout)
	}

	resp = executeDaemonRequest(daemonRequest{
		Command: "echo OUT_LINE && echo ERR_LINE >&2 && exit 42",
		Cwd:     "/tmp",
		Timeout: 10,
	})
	if !resp.OK || resp.ExitCode != 42 {
		t.Fatalf("expected exit_code=42, got %+v", resp)
	}
	if !strings.Contains(resp.Stdout, "OUT_LINE") || !strings.Contains(resp.Stderr, "ERR_LINE") {
		t.Fatalf("expected both stdout and stderr, got out=%q err=%q", resp.Stdout, resp.Stderr)
	}

	resp = executeDaemonRequest(daemonRequest{
		Command:        "python3 -c 'print(\"x\" * 5000)'",
		Cwd:            "/tmp",
		Timeout:        10,
		MaxOutputChars: 1000,
	})
	if !resp.OK || !strings.Contains(resp.Stdout, "...[truncated ") {
		t.Fatalf("expected truncated stdout, got len=%d", len(resp.Stdout))
	}

	resp = executeDaemonRequest(daemonRequest{Command: "echo hi", Cwd: "/nonexistent-dir-xyz-123"})
	if resp.OK {
		t.Fatalf("expected ok=false for missing cwd, got %+v", resp)
	}

	resp = executeDaemonRequest(daemonRequest{Command: "sleep 10", Cwd: "/tmp", Timeout: 1})
	if !resp.OK || !resp.TimedOut {
		t.Fatalf("expected timed_out=true, got %+v", resp)
	}
}

func TestSendToDaemonMissingSocket(t *testing.T) {
	t.Setenv("GEMINI_MAC_CONTROL_SOCKET", filepath.Join(shortTempDir(t), "missing.sock"))
	_, err := sendToDaemon(daemonRequest{Ping: true}, 5)
	if err == nil || !strings.Contains(err.Error(), "daemon socket not found") {
		t.Fatalf("expected missing socket error, got %v", err)
	}
}

func TestEndToEndUnixSocketBridgeAndConcurrency(t *testing.T) {
	sockPath := filepath.Join(shortTempDir(t), "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable in current sandbox: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(conn)
		}
	}()

	t.Setenv("GEMINI_MAC_CONTROL_SOCKET", sockPath)

	resp, err := sendToDaemon(daemonRequest{Ping: true}, 5)
	if err != nil || !resp.OK || !resp.Pong {
		t.Fatalf("ping over unix socket failed: resp=%+v err=%v", resp, err)
	}

	largePayload := strings.Repeat("A", 80*1024)
	reqArgs, _ := json.Marshal(map[string]any{
		"command": "wc -c | tr -d ' '",
		"cwd":     "/tmp",
		"stdin":   largePayload,
		"timeout": 10,
	})
	res, rpcErr := callTool("host_exec", reqArgs)
	if rpcErr != nil || res["isError"] != false {
		t.Fatalf("large stdin call failed: res=%#v rpcErr=%v", res, rpcErr)
	}
	text := res["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, "81920") {
		t.Fatalf("expected 81920 bytes counted, got %q", text)
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			args, _ := json.Marshal(map[string]any{
				"command": "echo CONCURRENT_OK",
				"cwd":     "/tmp",
				"timeout": 10,
			})
			r, rerr := callTool("host_exec", args)
			if rerr != nil {
				errs <- rerr
				return
			}
			if r["isError"] != false {
				errs <- os.ErrInvalid
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent request failed: %v", e)
	}
}

func TestFullBinaryDaemonMCPAndGracefulShutdown(t *testing.T) {
	tmpDir := shortTempDir(t)
	binPath := sharedTestBinary(t)

	sockDir := filepath.Join(tmpDir, "s")
	sockPath := filepath.Join(sockDir, "d.sock")

	daemonCmd := exec.Command(binPath, "daemon")
	daemonCmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	var daemonOut syncBuffer
	daemonCmd.Stdout = &daemonOut
	daemonCmd.Stderr = &daemonOut
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("failed to start daemon: %v", err)
	}
	defer func() {
		if daemonCmd.Process != nil {
			_ = daemonCmd.Process.Kill()
		}
	}()

	ready := false
	for i := 0; i < 100; i++ {
		if fi, err := os.Stat(sockPath); err == nil && (fi.Mode()&os.ModeSocket != 0) {
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Skipf("daemon could not create unix socket in current environment: %s", daemonOut.String())
	}

	if dirInfo, err := os.Stat(sockDir); err == nil {
		if perm := dirInfo.Mode().Perm(); perm != 0o700 {
			t.Fatalf("expected sockDir perm 0700, got %o", perm)
		}
	}
	if sockInfo, err := os.Stat(sockPath); err == nil {
		if perm := sockInfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected sockPath perm 0600, got %o", perm)
		}
	}

	pingCmd := exec.Command(binPath, "ping")
	pingCmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	if out, err := pingCmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "OK: gemini-mac-control-daemon running") {
		t.Fatalf("ping failed: err=%v out=%s", err, string(out))
	}

	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`not-valid-json`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"host_exec","arguments":{"command":"echo BINARY_E2E_OK","cwd":"/tmp","timeout":10}}}`,
	}, "\n") + "\n"

	mcpCmd := exec.Command(binPath, "mcp")
	mcpCmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	mcpCmd.Stdin = strings.NewReader(mcpInput)
	mcpOut, err := mcpCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mcp subprocess failed: err=%v out=%s", err, string(mcpOut))
	}
	outStr := string(mcpOut)
	if !strings.Contains(outStr, `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("missing initialize response in: %s", outStr)
	}
	if !strings.Contains(outStr, `"code":-32700`) {
		t.Fatalf("missing -32700 parse error in: %s", outStr)
	}
	if !strings.Contains(outStr, `BINARY_E2E_OK`) {
		t.Fatalf("missing BINARY_E2E_OK tool result in: %s", outStr)
	}

	if err := daemonCmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("failed to send SIGTERM: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- daemonCmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not shut down within 5s after SIGTERM")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket file to be removed on graceful shutdown, err=%v", err)
	}
}

func TestBuildProxyCommand(t *testing.T) {
	got := buildProxyCommand([]string{"python3", "/tmp/a'b/memory_mcp.py"})
	want := "'python3' '/tmp/a'\\''b/memory_mcp.py'"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}


func TestBoundedStreamHeadTailAndANSI(t *testing.T) {
	bs := newBoundedStream(4096)
	_, _ = bs.Write([]byte("HEAD_MARKER\n"))
	chunk := bytes.Repeat([]byte("M"), 1024)
	for i := 0; i < 512; i++ {
		_, _ = bs.Write(chunk)
	}
	_, _ = bs.Write([]byte("\n\x1b[31mTAIL_ERROR_LINE\x1b[0m\n"))

	if bs.TotalBytes() < 512*1024 {
		t.Fatalf("unexpected total bytes: %d", bs.TotalBytes())
	}
	out := bs.Render(1000, true)
	if !strings.Contains(out, "HEAD_MARKER") {
		t.Fatalf("expected HEAD_MARKER in output, got: %q", out[:minInt(len(out), 200)])
	}
	if !strings.Contains(out, "TAIL_ERROR_LINE") {
		t.Fatalf("expected TAIL_ERROR_LINE in output, got tail: %q", out[len(out)-minInt(len(out), 200):])
	}
	if strings.Contains(out, "\x1b[31m") {
		t.Fatalf("expected ANSI codes to be stripped, got: %q", out)
	}
	if !strings.Contains(out, "...[truncated ") {
		t.Fatalf("expected truncation marker in output")
	}
}

func TestParseHostJobArgs(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"list_ok", `{"action":"list"}`, false},
		{"status_ok", `{"action":"status","job_id":"j-1-abcd"}`, false},
		{"wait_ok", `{"action":"wait","job_id":"j-1-abcd","wait_seconds":5}`, false},
		{"kill_ok", `{"action":"kill","job_id":"j-1-abcd"}`, false},
		{"missing_action", `{}`, true},
		{"bad_action", `{"action":"restart"}`, true},
		{"missing_job_id", `{"action":"status"}`, true},
		{"wait_too_large", `{"action":"wait","job_id":"j-1","wait_seconds":999}`, true},
		{"unexpected_field", `{"action":"list","foo":1}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseHostJobArgs(json.RawMessage(tc.raw))
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s", tc.raw)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.raw, err)
			}
		})
	}
}

func TestAutoAsyncPromotionAndHostJobLifecycle(t *testing.T) {
	promote := 1
	resp := executeDaemonRequest(daemonRequest{
		Command:      "sleep 2 && echo PROMOTED_OK",
		Cwd:          "/tmp",
		Timeout:      10,
		PromoteAfter: &promote,
	})
	if !resp.OK || !resp.Promoted || resp.JobStatus != "running" || resp.JobID == "" {
		t.Fatalf("expected promoted running job, got %+v", resp)
	}

	listResp := executeDaemonRequest(daemonRequest{JobAction: "list"})
	if !listResp.OK || len(listResp.Jobs) == 0 {
		t.Fatalf("expected non-empty job list, got %+v", listResp)
	}

	waitResp := executeDaemonRequest(daemonRequest{
		JobAction:   "wait",
		JobID:       resp.JobID,
		WaitSeconds: 5,
	})
	if !waitResp.OK || waitResp.JobStatus != "done" || waitResp.ExitCode != 0 {
		t.Fatalf("expected completed promoted job, got %+v", waitResp)
	}
	if !strings.Contains(waitResp.Stdout, "PROMOTED_OK") {
		t.Fatalf("expected PROMOTED_OK in stdout, got %q", waitResp.Stdout)
	}

	// Test explicit async start + kill
	asyncResp := executeDaemonRequest(daemonRequest{
		Command: "sleep 30",
		Cwd:     "/tmp",
		Async:   true,
	})
	if !asyncResp.OK || asyncResp.JobStatus != "running" || asyncResp.JobID == "" {
		t.Fatalf("expected async running job, got %+v", asyncResp)
	}
	killResp := executeDaemonRequest(daemonRequest{
		JobAction: "kill",
		JobID:     asyncResp.JobID,
	})
	if !killResp.OK || killResp.JobStatus != "killed" {
		t.Fatalf("expected killed status, got %+v", killResp)
	}
}

func TestStatefulLongLivedProxy(t *testing.T) {
	tmpDir := shortTempDir(t)
	binPath := sharedTestBinary(t)

	sockPath := filepath.Join(tmpDir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(c)
		}
	}()

	// Stateful python server that increments an in-memory counter per stdin line.
	pyCode := `import sys
n = 0
for line in sys.stdin:
    n += 1
    sys.stdout.write(f"count={n}:{line.strip()}\n")
    sys.stdout.flush()
`
	proxyCmd := exec.Command(binPath, "proxy", "python3", "-u", "-c", pyCode)
	proxyCmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	proxyCmd.Stdin = strings.NewReader("first\nsecond\n")
	out, err := proxyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("stateful proxy failed: %v\nout=%s", err, string(out))
	}
	got := string(out)
	if !strings.Contains(got, "count=1:first") || !strings.Contains(got, "count=2:second") {
		t.Fatalf("expected stateful counter 1 and 2 across single process, got: %q", got)
	}
}


func TestBoundedStreamUTF8SplitBoundary(t *testing.T) {
	bs := newBoundedStream(2048)
	// Repeated 3-byte UTF-8 CJK chars force splits across head/tail byte boundaries.
	cjk := strings.Repeat("中", 2000)
	_, _ = bs.Write([]byte(cjk))
	out := bs.Render(500, false)
	if !utf8.ValidString(out) {
		t.Fatalf("rendered output is not valid UTF-8")
	}
	if !strings.Contains(out, "...[truncated ") {
		t.Fatalf("expected truncation marker for oversized CJK stream")
	}
}

func TestHostJobWaitTimeoutAndNotFound(t *testing.T) {
	resp := executeDaemonRequest(daemonRequest{
		Command: "sleep 10",
		Cwd:     "/tmp",
		Async:   true,
	})
	if !resp.OK || resp.JobID == "" {
		t.Fatalf("failed to start async job: %+v", resp)
	}
	defer executeDaemonRequest(daemonRequest{JobAction: "kill", JobID: resp.JobID})

	waitResp := executeDaemonRequest(daemonRequest{
		JobAction:   "wait",
		JobID:       resp.JobID,
		WaitSeconds: 1,
	})
	if !waitResp.OK || waitResp.JobStatus != "running" {
		t.Fatalf("expected still-running job after 1s wait, got %+v", waitResp)
	}

	missing := executeDaemonRequest(daemonRequest{
		JobAction: "status",
		JobID:     "j-does-not-exist",
	})
	if missing.OK {
		t.Fatalf("expected ok=false for missing job_id, got %+v", missing)
	}
}

func TestDoctorSubcommand(t *testing.T) {
	tmpDir := shortTempDir(t)
	binPath := sharedTestBinary(t)

	sockDir := filepath.Join(tmpDir, "s")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	sockPath := filepath.Join(sockDir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable: %v", err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(c)
		}
	}()

	cmd := exec.Command(binPath, "doctor")
	cmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("doctor failed: %v\nout=%s", err, string(out))
	}
	got := string(out)
	if !strings.Contains(got, "daemon: running") || !strings.Contains(got, "version="+serverVersion) {
		t.Fatalf("unexpected doctor output: %s", got)
	}
}


func TestInstallScriptOneClickConfigMerge(t *testing.T) {
	fakeHome := shortTempDir(t)
	cfgDir := filepath.Join(fakeHome, ".gemini", "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir cfgDir: %v", err)
	}
	cfgPath := filepath.Join(cfgDir, "mcp_config.json")
	existing := `{"mcpServers":{"existing-tool":{"command":"/bin/echo","args":["ok"]}}}`
	if err := os.WriteFile(cfgPath, []byte(existing), 0o644); err != nil {
		t.Fatalf("write existing config: %v", err)
	}

	cmd := exec.Command("bash", "./install.sh", "--configure-gemini", "--skip-launchd")
	cmd.Env = append(os.Environ(), "HOME="+fakeHome)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install.sh failed: %v\nout=%s", err, string(out))
	}

	binPath := filepath.Join(fakeHome, ".local", "bin", "gemini-mac-control")
	if fi, err := os.Stat(binPath); err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable binary at %s, err=%v", binPath, err)
	}

	plistPath := filepath.Join(fakeHome, "Library", "LaunchAgents", "io.github.exposir.gemini-mac-control.plist")
	plistBytes, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("expected plist at %s: %v", plistPath, err)
	}
	if !strings.Contains(string(plistBytes), binPath) {
		t.Fatalf("plist missing binary path %s", binPath)
	}

	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read merged mcp_config.json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawCfg, &parsed); err != nil {
		t.Fatalf("invalid merged JSON: %v", err)
	}
	servers := parsed["mcpServers"].(map[string]any)
	if _, ok := servers["existing-tool"]; !ok {
		t.Fatalf("existing MCP server was clobbered: %#v", servers)
	}
	gmc, ok := servers["gemini-mac-control"].(map[string]any)
	if !ok || gmc["command"] != binPath {
		t.Fatalf("gemini-mac-control entry invalid: %#v", gmc)
	}
	if _, err := os.Stat(cfgPath + ".bak"); err != nil {
		t.Fatalf("expected backup file %s.bak to exist", cfgPath)
	}

	// Verify symlinked mcp_config.json (common dotfiles setup) stays a symlink after --configure-gemini.
	dotfilesCfg := filepath.Join(fakeHome, "dotfiles", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(dotfilesCfg), 0o755); err != nil {
		t.Fatalf("mkdir dotfiles: %v", err)
	}
	if err := os.WriteFile(dotfilesCfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("write dotfilesCfg: %v", err)
	}
	_ = os.Remove(cfgPath)
	if err := os.Symlink(dotfilesCfg, cfgPath); err != nil {
		t.Fatalf("symlink mcp_config.json: %v", err)
	}
	cmd2 := exec.Command("bash", "./install.sh", "--configure-gemini", "--skip-launchd")
	cmd2.Env = append(os.Environ(), "HOME="+fakeHome)
	if out2, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("install.sh on symlinked config failed: %v\nout=%s", err, string(out2))
	}
	if li, err := os.Lstat(cfgPath); err != nil || li.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to remain a symlink, lstat err=%v", cfgPath, err)
	}
	dotBytes, err := os.ReadFile(dotfilesCfg)
	if err != nil || !strings.Contains(string(dotBytes), `"gemini-mac-control"`) {
		t.Fatalf("expected symlink target %s to contain gemini-mac-control, got %q", dotfilesCfg, string(dotBytes))
	}
}

func TestDoctorMCPConfigAndGeminiSwiftDataChecks(t *testing.T) {
	sqliteBin := "/usr/bin/sqlite3"
	if _, err := os.Stat(sqliteBin); err != nil {
		t.Skip("sqlite3 binary not available")
	}

	tmpDir := shortTempDir(t)
	binPath := sharedTestBinary(t)

	sockDir := filepath.Join(tmpDir, "s")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("mkdir sockDir: %v", err)
	}
	sockPath := filepath.Join(sockDir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable: %v", err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(c)
		}
	}()

	cfgPath := filepath.Join(tmpDir, "mcp_config.json")
	cfgJSON := `{"mcpServers":{"gemini-mac-control":{"command":"` + binPath + `","args":["mcp"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatalf("write cfgPath: %v", err)
	}

	storePath := filepath.Join(tmpDir, "custom-local-mcp-servers.store")
	initSQL := `CREATE TABLE ZPERSISTENTCUSTOMLOCALMCPSERVER (
		Z_PK INTEGER PRIMARY KEY,
		ZISBUNDLED INTEGER,
		ZID VARCHAR,
		ZNAME VARCHAR,
		ZCOMMAND VARCHAR,
		ZSUPPORTEDOPERATIONSDATA BLOB
	);
	INSERT INTO ZPERSISTENTCUSTOMLOCALMCPSERVER VALUES (1, 1, 'git', 'Git', 'git_mcp_server', '[{"name":"git_status"}]');`
	if out, err := exec.Command(sqliteBin, storePath, initSQL).CombinedOutput(); err != nil {
		t.Fatalf("init sqlite store: %v\n%s", err, string(out))
	}

	baseEnv := append(os.Environ(),
		"GEMINI_MAC_CONTROL_SOCKET="+sockPath,
		"GEMINI_MCP_CONFIG="+cfgPath,
		"GEMINI_APP_MCP_STORE="+storePath,
		"GEMINI_APP_BUNDLE="+filepath.Join(tmpDir, "Gemini.app"),
	)

	// 1. Before approval in Gemini.app: mcp_config is [OK], gemini_app warns about 0 cached tools.
	cmd1 := exec.Command(binPath, "doctor")
	cmd1.Env = baseEnv
	out1, err := cmd1.CombinedOutput()
	if err != nil {
		t.Fatalf("doctor unapproved failed: %v\n%s", err, string(out1))
	}
	s1 := string(out1)
	if !strings.Contains(s1, `[OK]   mcp_config: "gemini-mac-control"`) {
		t.Fatalf("expected mcp_config OK, got:\n%s", s1)
	}
	if !strings.Contains(s1, `[WARN] gemini_app: "gemini-mac-control" not yet approved`) {
		t.Fatalf("expected gemini_app unapproved warning, got:\n%s", s1)
	}

	// 2. After one-time approval caches tool schema in SwiftData (including UI-generated suffixed ID + space-separated command): gemini_app reports [OK].
	approveSQL := `INSERT INTO ZPERSISTENTCUSTOMLOCALMCPSERVER VALUES (2, 0, 'gemini-mac-control-8f3c2d', 'gemini-mac-control', '` + binPath + ` mcp', '[{"name":"host_exec"},{"name":"host_job"}]');`
	if out, err := exec.Command(sqliteBin, storePath, approveSQL).CombinedOutput(); err != nil {
		t.Fatalf("insert approved row: %v\n%s", err, string(out))
	}
	cmd2 := exec.Command(binPath, "doctor")
	cmd2.Env = baseEnv
	out2, err := cmd2.CombinedOutput()
	if err != nil {
		t.Fatalf("doctor approved failed: %v\n%s", err, string(out2))
	}
	s2 := string(out2)
	if !strings.Contains(s2, `[OK]   gemini_app: SwiftData tool schema cached`) {
		t.Fatalf("expected gemini_app SwiftData OK, got:\n%s", s2)
	}
}

func TestDoctorEdgeCasesAndMultiRowPrecedence(t *testing.T) {
	tmpDir := shortTempDir(t)

	// 1. checkMCPConfig edge cases (unit-tested directly by capturing stdout).
	captureStdout := func(fn func()) string {
		orig := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		os.Stdout = w
		fn()
		_ = w.Close()
		os.Stdout = orig
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		_ = r.Close()
		return buf.String()
	}

	missingCfg := filepath.Join(tmpDir, "nope.json")
	if out := captureStdout(func() { checkMCPConfig(missingCfg, "gemini-mac-control") }); !strings.Contains(out, "not found") {
		t.Fatalf("expected not found warning, got: %q", out)
	}

	badCfg := filepath.Join(tmpDir, "bad.json")
	_ = os.WriteFile(badCfg, []byte("{broken"), 0o644)
	if out := captureStdout(func() { checkMCPConfig(badCfg, "gemini-mac-control") }); !strings.Contains(out, "invalid JSON") {
		t.Fatalf("expected invalid JSON warning, got: %q", out)
	}

	otherCfg := filepath.Join(tmpDir, "other.json")
	_ = os.WriteFile(otherCfg, []byte(`{"mcpServers":{"other":{"command":"/bin/echo"}}}`), 0o644)
	if out := captureStdout(func() { checkMCPConfig(otherCfg, "gemini-mac-control") }); !strings.Contains(out, "not registered") {
		t.Fatalf("expected not registered warning, got: %q", out)
	}

	disabledCfg := filepath.Join(tmpDir, "disabled.json")
	_ = os.WriteFile(disabledCfg, []byte(`{"mcpServers":{"gemini-mac-control":{"command":"/bin/echo","disabled":true}}}`), 0o644)
	if out := captureStdout(func() { checkMCPConfig(disabledCfg, "gemini-mac-control") }); !strings.Contains(out, "is disabled") {
		t.Fatalf("expected disabled warning, got: %q", out)
	}

	emptyCmdCfg := filepath.Join(tmpDir, "empty_cmd.json")
	_ = os.WriteFile(emptyCmdCfg, []byte(`{"mcpServers":{"gemini-mac-control":{"command":"   "}}}`), 0o644)
	if out := captureStdout(func() { checkMCPConfig(emptyCmdCfg, "gemini-mac-control") }); !strings.Contains(out, "empty command") {
		t.Fatalf("expected empty command warning, got: %q", out)
	}

	missingBinCfg := filepath.Join(tmpDir, "missing_bin.json")
	_ = os.WriteFile(missingBinCfg, []byte(`{"mcpServers":{"gemini-mac-control":{"command":"/nonexistent/gemini-mac-control"}}}`), 0o644)
	if out := captureStdout(func() { checkMCPConfig(missingBinCfg, "gemini-mac-control") }); !strings.Contains(out, "command missing on disk") {
		t.Fatalf("expected command missing on disk warning, got: %q", out)
	}

	// 2. checkGeminiAppSwiftData edge cases:
	// 2a. Neither Gemini.app nor store exists -> silent skip.
	noStore := filepath.Join(tmpDir, "missing.store")
	noApp := filepath.Join(tmpDir, "MissingGemini.app")
	if out := captureStdout(func() {
		checkGeminiAppSwiftData(noStore, noApp, "gemini-mac-control", "/tmp/gemini-mac-control")
	}); out != "" {
		t.Fatalf("expected silent skip when Gemini.app is not installed, got: %q", out)
	}

	// 2b. Gemini.app exists, but SwiftData store not created yet.
	fakeApp := filepath.Join(tmpDir, "FakeGemini.app")
	_ = os.MkdirAll(fakeApp, 0o755)
	if out := captureStdout(func() {
		checkGeminiAppSwiftData(noStore, fakeApp, "gemini-mac-control", "/tmp/gemini-mac-control")
	}); !strings.Contains(out, "SwiftData store not initialized yet") {
		t.Fatalf("expected uninitialized store warning, got: %q", out)
	}

	// 2c. Row with 0 cached tools ("[]"), then superseded by a second row with cached tools.
	sqliteBin := "/usr/bin/sqlite3"
	if _, err := os.Stat(sqliteBin); err != nil {
		return
	}
	multiStore := filepath.Join(tmpDir, "multi.store")
	sqlInit := `CREATE TABLE ZPERSISTENTCUSTOMLOCALMCPSERVER (
		Z_PK INTEGER PRIMARY KEY,
		ZISBUNDLED INTEGER,
		ZID VARCHAR,
		ZNAME VARCHAR,
		ZCOMMAND VARCHAR,
		ZSUPPORTEDOPERATIONSDATA BLOB
	);
	INSERT INTO ZPERSISTENTCUSTOMLOCALMCPSERVER VALUES (1, 0, 'gemini-mac-control-stale', 'gemini-mac-control', '/tmp/gemini-mac-control mcp', '[]');`
	if out, err := exec.Command(sqliteBin, multiStore, sqlInit).CombinedOutput(); err != nil {
		t.Fatalf("init multiStore: %v\n%s", err, string(out))
	}
	if out := captureStdout(func() {
		checkGeminiAppSwiftData(multiStore, fakeApp, "gemini-mac-control", "/tmp/gemini-mac-control")
	}); !strings.Contains(out, "exists in SwiftData with 0 cached tools") {
		t.Fatalf("expected 0 cached tools warning, got: %q", out)
	}

	// Insert active row with Z_PK=2 and non-empty schema; must prefer the valid row over Z_PK=1.
	sqlActive := `INSERT INTO ZPERSISTENTCUSTOMLOCALMCPSERVER VALUES (2, 0, 'gemini-mac-control-active', 'gemini-mac-control', '/tmp/gemini-mac-control mcp', '[{"name":"host_exec"},{"name":"host_job"}]');`
	if out, err := exec.Command(sqliteBin, multiStore, sqlActive).CombinedOutput(); err != nil {
		t.Fatalf("insert active row: %v\n%s", err, string(out))
	}
	if out := captureStdout(func() {
		checkGeminiAppSwiftData(multiStore, fakeApp, "gemini-mac-control", "/tmp/gemini-mac-control")
	}); !strings.Contains(out, `[OK]   gemini_app: SwiftData tool schema cached (id=gemini-mac-control-active`) {
		t.Fatalf("expected active row to win over stale empty row, got: %q", out)
	}
}

func TestUninstallScriptRemovesBinaryPlistAndSocket(t *testing.T) {
	fakeHome := shortTempDir(t)
	installCmd := exec.Command("bash", "./install.sh", "--configure-gemini", "--skip-launchd")
	installCmd.Env = append(os.Environ(), "HOME="+fakeHome)
	if out, err := installCmd.CombinedOutput(); err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, string(out))
	}

	binPath := filepath.Join(fakeHome, ".local", "bin", "gemini-mac-control")
	plistPath := filepath.Join(fakeHome, "Library", "LaunchAgents", "io.github.exposir.gemini-mac-control.plist")
	sockPath := filepath.Join(fakeHome, ".local", "share", "gemini-mac-control", "daemon.sock")
	if err := os.WriteFile(sockPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatalf("create dummy socket file: %v", err)
	}

	uninstallCmd := exec.Command("bash", "./uninstall.sh", "--skip-launchd")
	uninstallCmd.Env = append(os.Environ(), "HOME="+fakeHome)
	if out, err := uninstallCmd.CombinedOutput(); err != nil {
		t.Fatalf("uninstall.sh failed: %v\n%s", err, string(out))
	}

	for _, p := range []string{binPath, plistPath, sockPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed by uninstall.sh, stat err=%v", p, err)
		}
	}
}

func TestGeminiAppSandboxExecBridgeEndToEnd(t *testing.T) {
	sandboxExec := "/usr/bin/sandbox-exec"
	if _, err := os.Stat(sandboxExec); err != nil {
		t.Skip("macOS /usr/bin/sandbox-exec not available")
	}

	// Resolve real /tmp (/private/tmp on macOS) so SBPL subpath rules match kernel vnode paths.
	fakeHome, err := filepath.EvalSymlinks(shortTempDir(t))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	localBinDir := filepath.Join(fakeHome, ".local", "bin")
	localShareDir := filepath.Join(fakeHome, ".local", "share", "gemini-mac-control")
	protectedDir := filepath.Join(fakeHome, "unconnected-repo")
	for _, d := range []string{localBinDir, localShareDir, protectedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	secretFile := filepath.Join(protectedDir, "README.md")
	if err := os.WriteFile(secretFile, []byte("SANDBOX_ESCAPE_VERIFIED_OK\n"), 0o600); err != nil {
		t.Fatalf("write secretFile: %v", err)
	}

	srcBin := sharedTestBinary(t)
	binPath := filepath.Join(localBinDir, "gemini-mac-control")
	if err := os.Symlink(srcBin, binPath); err != nil {
		t.Fatalf("symlink sandbox binary: %v", err)
	}

	sockPath := filepath.Join(localShareDir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable: %v", err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(c)
		}
	}()

	// Replicate Gemini.app v1.156 Default MCP Sandbox: allow ~/.local & outbound socket, explicitly deny protectedDir.
	dotLocal := filepath.Join(fakeHome, ".local")
	sbpl := "(version 1)\n" +
		"(allow default)\n" +
		"(deny file-read* file-write* (subpath \"" + protectedDir + "\"))\n" +
		"(allow file-read* file-write* process-exec* file-map-executable (subpath \"" + dotLocal + "\"))\n"

	// 1. Sanity-check that the sandbox genuinely blocks direct reads of protectedDir.
	catBlocked := exec.Command(sandboxExec, "-p", sbpl, "/bin/cat", secretFile)
	if out, err := catBlocked.CombinedOutput(); err == nil {
		t.Fatalf("expected sandbox-exec to block direct /bin/cat of %s, but succeeded with %q", secretFile, string(out))
	}

	// 2. Run `gemini-mac-control mcp` INSIDE sandbox-exec and verify host_exec reads protectedDir via the host daemon.
	reqs := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"GeminiMacOS","version":"1.156.8"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"host_exec","arguments":{"command":"cat README.md","cwd":"` + protectedDir + `"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"host_job","arguments":{"action":"list"}}}`,
	}, "\n") + "\n"

	mcpCmd := exec.Command(sandboxExec, "-p", sbpl, binPath, "mcp")
	mcpCmd.Env = append(os.Environ(), "HOME="+fakeHome, "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	mcpCmd.Stdin = strings.NewReader(reqs)
	out, err := mcpCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sandboxed mcp bridge failed: %v\nout=%s", err, string(out))
	}
	got := string(out)
	if !strings.Contains(got, "SANDBOX_ESCAPE_VERIFIED_OK") {
		t.Fatalf("expected SANDBOX_ESCAPE_VERIFIED_OK from sandboxed MCP bridge, got:\n%s", got)
	}
	if !strings.Contains(got, `"isError":false`) {
		t.Fatalf("expected non-error tool responses, got:\n%s", got)
	}
}

func TestBinaryCorruptionAndMassiveFloodLinearTime(t *testing.T) {
	// 256 KB stream cap (same as production defaultStreamCapBytes) hit by a 4 MB flood
	// containing ANSI escapes, CJK multi-byte runes, 4-byte emojis, AND raw non-UTF-8
	// binary bytes near the start of head and near the end of tail.
	bs := newBoundedStream(defaultStreamCapBytes)

	var chunk bytes.Buffer
	chunk.WriteString("\x1b[32m[COMPILER]\x1b[0m 编译诊断：模块加载正常 🚀 ")
	chunk.Write([]byte{0xff, 0x80, 0xfe}) // invalid interior UTF-8 bytes
	chunk.WriteString("line_payload=" + strings.Repeat("x", 180) + "\n")
	block := chunk.Bytes()

	start := time.Now()
	_, _ = bs.Write([]byte("\x1b[1;34m[BUILD_START: target=arm64-apple-darwin]\x1b[0m\n"))
	_, _ = bs.Write([]byte{0xff, 0xfe}) // invalid bytes right near index 50 of head!
	written := 0
	for written < 4*1024*1024 {
		n, _ := bs.Write(block)
		written += n
	}
	_, _ = bs.Write([]byte{0x80, 0xff}) // invalid bytes near the end of tail!
	_, _ = bs.Write([]byte("\n\x1b[1;31mPANIC_TAIL_MARKER: root_cause=nil_pointer_deref 栈回溯完成\x1b[0m\n"))

	rendered := bs.Render(defaultMaxOutput, true)
	elapsed := time.Since(start)

	if elapsed > 1500*time.Millisecond {
		t.Fatalf("expected O(N) linear flood + render (<1.5s even under -race), took %v", elapsed)
	}
	if !utf8.ValidString(rendered) {
		t.Fatalf("rendered output must be 100%% valid UTF-8 for JSON-RPC marshaling")
	}
	if strings.Contains(rendered, "\x1b[") {
		t.Fatalf("expected ANSI escape sequences to be stripped")
	}
	if !strings.Contains(rendered, "[BUILD_START: target=arm64-apple-darwin]") {
		t.Fatalf("head build marker was wiped out by binary byte sanitization:\n%.300s", rendered)
	}
	if !strings.Contains(rendered, "PANIC_TAIL_MARKER: root_cause=nil_pointer_deref 栈回溯完成") {
		t.Fatalf("tail panic stack trace missing from rendered output")
	}
}

func TestDetachedDaemonPipeInheritanceDoesNotHangWait(t *testing.T) {
	tmpDir := shortTempDir(t)
	pidFile := filepath.Join(tmpDir, "detached.pid")

	// Spawn a detached setsid() child that deliberately keeps stdout/stderr FDs open for 60s
	// while the parent shell exits immediately with code 0 (and a second run with code 42).
	pyCmd := fmt.Sprintf(
		`python3 -c 'import subprocess, sys; p = subprocess.Popen(["sleep", "60"], start_new_session=True); open(%q, "w").write(str(p.pid)); print("DETACHED_LAUNCH_OK"); sys.stdout.flush()'`,
		pidFile,
	)
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	zero := 0
	t0 := time.Now()
	resp := executeDaemonRequest(daemonRequest{
		Command:      pyCmd,
		Cwd:          tmpDir,
		Timeout:      30,
		PromoteAfter: &zero,
	})
	dt := time.Since(t0)
	if !resp.OK || resp.ExitCode != 0 {
		t.Fatalf("expected exit_code=0 despite WaitDelay pipe close, got resp=%+v", resp)
	}
	if !strings.Contains(resp.Stdout, "DETACHED_LAUNCH_OK") {
		t.Fatalf("missing stdout before parent exit: %q", resp.Stdout)
	}
	if dt > 6*time.Second {
		t.Fatalf("cmd.Wait hung waiting on detached grandchild pipe (%v > 6s)", dt)
	}

	// Verify non-zero exit status is still preserved when WaitDelay closes leaked pipes.
	pidFile2 := filepath.Join(tmpDir, "detached2.pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile2); err == nil {
			if pid, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	pyFailCmd := fmt.Sprintf(
		`python3 -c 'import subprocess, sys; p = subprocess.Popen(["sleep", "60"], start_new_session=True); open(%q, "w").write(str(p.pid)); print("FAILING_PARENT"); sys.stdout.flush(); sys.exit(42)'`,
		pidFile2,
	)
	resp2 := executeDaemonRequest(daemonRequest{
		Command:      pyFailCmd,
		Cwd:          tmpDir,
		Timeout:      30,
		PromoteAfter: &zero,
	})
	if !resp2.OK || resp2.ExitCode != 42 {
		t.Fatalf("expected non-zero exit_code=42 preserved under WaitDelay, got %+v", resp2)
	}
}

func TestGrandchildProcessTreeReapingAndDevServerLifecycle(t *testing.T) {
	tmpDir := shortTempDir(t)
	serverPidFile := filepath.Join(tmpDir, "server.pid")
	workerPidFile := filepath.Join(tmpDir, "worker.pid")
	serverScript := filepath.Join(tmpDir, "dev_server.py")

	pySrc := `import http.server, json, os, socketserver, subprocess, sys

worker = subprocess.Popen(["sleep", "120"])
open(sys.argv[1], "w").write(str(os.getpid()))
open(sys.argv[2], "w").write(str(worker.pid))

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = json.dumps({"ok": True, "path": self.path, "worker_pid": worker.pid}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
        print(f"REQ_LOG:{self.path}", flush=True)
    def log_message(self, fmt, *args):
        pass

with socketserver.TCPServer(("127.0.0.1", 0), Handler) as httpd:
    port = httpd.server_address[1]
    print(f"DEV_SERVER_PORT={port}", flush=True)
    httpd.serve_forever()
`
	if err := os.WriteFile(serverScript, []byte(pySrc), 0o644); err != nil {
		t.Fatalf("write dev_server.py: %v", err)
	}

	startResp := executeDaemonRequest(daemonRequest{
		Command: fmt.Sprintf("python3 -u %q %q %q", serverScript, serverPidFile, workerPidFile),
		Cwd:     tmpDir,
		Async:   true,
	})
	if !startResp.OK || startResp.JobID == "" {
		t.Fatalf("failed to start async dev server: %+v", startResp)
	}
	jobID := startResp.JobID
	t.Cleanup(func() {
		_ = executeDaemonRequest(daemonRequest{JobAction: "kill", JobID: jobID})
	})

	// Wait until DEV_SERVER_PORT=<port> appears in live streaming stdout.
	var port int
	for i := 0; i < 50; i++ {
		st := executeDaemonRequest(daemonRequest{JobAction: "status", JobID: jobID})
		if idx := strings.Index(st.Stdout, "DEV_SERVER_PORT="); idx >= 0 {
			line := st.Stdout[idx+len("DEV_SERVER_PORT="):]
			if nl := strings.IndexByte(line, '\n'); nl >= 0 {
				line = line[:nl]
			}
			if p, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && p > 0 {
				port = p
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if port == 0 {
		st := executeDaemonRequest(daemonRequest{JobAction: "status", JobID: jobID})
		t.Fatalf("dev server never reported listening port; stdout=%q stderr=%q", st.Stdout, st.Stderr)
	}

	// Perform live HTTP integration calls against the background dev server.
	client := &http.Client{Timeout: 3 * time.Second}
	httpResp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/health", port))
	if err != nil {
		t.Fatalf("GET /api/v1/health failed: %v", err)
	}
	respBytes, _ := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if httpResp.StatusCode != 200 || !strings.Contains(string(respBytes), `"/api/v1/health"`) {
		t.Fatalf("unexpected HTTP response: status=%d body=%s", httpResp.StatusCode, string(respBytes))
	}

	serverPIDBytes, err := os.ReadFile(serverPidFile)
	if err != nil {
		t.Fatalf("read server.pid: %v", err)
	}
	workerPIDBytes, err := os.ReadFile(workerPidFile)
	if err != nil {
		t.Fatalf("read worker.pid: %v", err)
	}
	serverPID, _ := strconv.Atoi(strings.TrimSpace(string(serverPIDBytes)))
	workerPID, _ := strconv.Atoi(strings.TrimSpace(string(workerPIDBytes)))

	// Verify request log streamed into job stdout before killing.
	stBefore := executeDaemonRequest(daemonRequest{JobAction: "status", JobID: jobID})
	if !strings.Contains(stBefore.Stdout, "REQ_LOG:/api/v1/health") {
		t.Fatalf("expected live request log in job status, got: %q", stBefore.Stdout)
	}

	// Kill the job and verify BOTH child (python server) and grandchild (sleep worker) are reaped.
	killResp := executeDaemonRequest(daemonRequest{JobAction: "kill", JobID: jobID})
	if !killResp.OK || killResp.JobStatus != "killed" {
		t.Fatalf("expected status=killed, got %+v", killResp)
	}

	for _, pid := range []int{serverPID, workerPID} {
		dead := false
		for i := 0; i < 30; i++ {
			err := syscall.Kill(pid, 0)
			if errors.Is(err, syscall.ESRCH) {
				dead = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !dead {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("orphan process pid=%d survived process-group kill!", pid)
		}
	}
}

func TestParallelMCPAgentToolFanOutAndLargeStdinCodegen(t *testing.T) {
	tmpDir := shortTempDir(t)
	sockPath := filepath.Join(tmpDir, "fanout.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(c)
		}
	}()

	// Synthesize a 180 KB realistic multi-language source artifact with quotes, $VARS, backticks, and CJK
	// to verify large JSON-RPC lines (>64 KB bufio default) and byte-exact stdin code generation.
	var srcBuilder strings.Builder
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&srcBuilder, "// 模块 #%04d: price=$19.99 `raw_template` \"quoted\" 'single' 架构校验\nfunc handler%04d() string { return `ok_%04d` }\n", i, i, i)
	}
	largeSource := srcBuilder.String()
	wantHash := sha256.Sum256([]byte(largeSource))
	wantHex := hex.EncodeToString(wantHash[:])
	targetCodeFile := filepath.Join(tmpDir, "generated_module.go")

	var reqLines []string
	reqLines = append(reqLines,
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"AntigravityBench","version":"2.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	)

	// Request 1: write 180 KB source file via stdin and print its sha256.
	req1Args, _ := json.Marshal(map[string]any{
		"command": "cat > " + shellQuote(targetCodeFile) + " && shasum -a 256 " + shellQuote(targetCodeFile),
		"cwd":     tmpDir,
		"stdin":   largeSource,
	})
	reqLines = append(reqLines, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"host_exec","arguments":%s}}`, string(req1Args)))

	// Requests 2..20: 19 parallel agent tool calls (env isolation, python compute, file stats, subshell pipelines).
	const totalCalls = 20
	for id := 2; id <= totalCalls; id++ {
		args, _ := json.Marshal(map[string]any{
			"command": `python3 -c 'import os, hashlib; tag = os.environ["AGENT_TASK_TAG"]; print(tag + ":" + hashlib.sha256(tag.encode()).hexdigest()[:12])'`,
			"cwd":     tmpDir,
			"env": map[string]string{
				"AGENT_TASK_TAG": fmt.Sprintf("PARALLEL_WORKER_%02d", id),
			},
		})
		reqLines = append(reqLines, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"host_exec","arguments":%s}}`, id, string(args)))
	}

	binPath := sharedTestBinary(t)
	mcpCmd := exec.Command(binPath, "mcp")
	mcpCmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	mcpCmd.Stdin = strings.NewReader(strings.Join(reqLines, "\n") + "\n")
	out, err := mcpCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("parallel mcp fan-out failed: %v\nout=%s", err, string(out))
	}

	seenIDs := make(map[int]string)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp struct {
			ID     int `json:"id"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *rpcError `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("unmarshal rpc line: %v\nline=%s", err, line)
		}
		if resp.Error != nil {
			t.Fatalf("rpc id=%d returned error: %+v", resp.ID, resp.Error)
		}
		if resp.ID >= 1 && resp.Result.IsError {
			t.Fatalf("tool call id=%d returned isError=true: %+v", resp.ID, resp.Result)
		}
		if len(resp.Result.Content) > 0 {
			seenIDs[resp.ID] = resp.Result.Content[0].Text
		}
	}

	if !strings.Contains(seenIDs[1], wantHex) {
		t.Fatalf("180KB stdin codegen sha256 mismatch: want %s, got %q", wantHex, seenIDs[1])
	}
	diskBytes, err := os.ReadFile(targetCodeFile)
	if err != nil || string(diskBytes) != largeSource {
		t.Fatalf("generated disk file content mismatch (len=%d vs %d, err=%v)", len(diskBytes), len(largeSource), err)
	}
	for id := 2; id <= totalCalls; id++ {
		wantTag := fmt.Sprintf("PARALLEL_WORKER_%02d:", id)
		if !strings.Contains(seenIDs[id], wantTag) {
			t.Fatalf("parallel worker id=%d cross-talk or missing tag %q: got %q", id, wantTag, seenIDs[id])
		}
	}

	// Also verify jobManager deterministic ordering & maxRetainedJobs eviction protects running jobs.
	jm := newJobManager()
	longCmd1 := exec.Command("sleep", "30")
	longCmd1.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	run1, err := jm.startManagedJob(longCmd1, "sleep 30 #1", tmpDir, newBoundedStream(2048), newBoundedStream(2048), 0)
	if err != nil {
		t.Fatalf("start run1: %v", err)
	}
	jm.register(run1)

	longCmd2 := exec.Command("sleep", "30")
	longCmd2.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	run2, err := jm.startManagedJob(longCmd2, "sleep 30 #2", tmpDir, newBoundedStream(2048), newBoundedStream(2048), 0)
	if err != nil {
		t.Fatalf("start run2: %v", err)
	}
	jm.register(run2)
	t.Cleanup(func() {
		_ = jm.handleJobAction(daemonRequest{JobAction: "kill", JobID: run1.id})
		_ = jm.handleJobAction(daemonRequest{JobAction: "kill", JobID: run2.id})
	})

	// Register 110 already-finished synthetic jobs to trigger evictLocked (> maxRetainedJobs=100).
	for i := 0; i < 110; i++ {
		seq, id := jm.nextID()
		doneJob := &managedJob{
			seq:        seq,
			id:         id,
			command:    fmt.Sprintf("fast-job-%d", i),
			cwd:        tmpDir,
			startedAt:  time.Now(),
			finishedAt: time.Now().Add(time.Duration(i) * time.Millisecond),
			status:     "done",
			stdout:     newBoundedStream(2048),
			stderr:     newBoundedStream(2048),
			doneCh:     make(chan struct{}),
		}
		close(doneJob.doneCh)
		jm.register(doneJob)
	}

	runningCount, totalRetained := jm.counts()
	if runningCount != 2 || totalRetained != maxRetainedJobs {
		t.Fatalf("expected 2 running and %d retained after eviction, got running=%d retained=%d", maxRetainedJobs, runningCount, totalRetained)
	}
	listed := jm.list()
	if len(listed) != maxRetainedJobs || listed[0].ID != run2.id || listed[1].ID != run1.id {
		t.Fatalf("expected running jobs sorted deterministically by descending seq ([%s, %s]), got [%s, %s]",
			run2.id, run1.id, listed[0].ID, listed[1].ID)
	}
}

func TestStatefulProxyLargeFrameAndAbruptClientDisconnectCleanup(t *testing.T) {
	tmpDir := shortTempDir(t)
	sockPath := filepath.Join(tmpDir, "proxy_stress.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket listen unavailable: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleDaemonConn(c)
		}
	}()

	proxyPidFile := filepath.Join(tmpDir, "proxy_server.pid")
	childPidFile := filepath.Join(tmpDir, "proxy_child.pid")
	proxyScript := filepath.Join(tmpDir, "stateful_mcp.py")

	// Stateful server spawns a child helper, echoes >128KB frames with incremental session state,
	// and deliberately ignores stdin EOF (sleeping 60s) to verify daemon forces process-group cleanup!
	pyCode := `import json, os, subprocess, sys, time

child = subprocess.Popen(["sleep", "120"])
open(sys.argv[1], "w").write(str(os.getpid()))
open(sys.argv[2], "w").write(str(child.pid))

turn = 0
for raw in sys.stdin:
    msg = json.loads(raw)
    turn += 1
    reply = {"id": msg["id"], "turn": turn, "echo_len": len(msg["payload"]), "digest": msg["payload"][:16] + "..." + msg["payload"][-16:]}
    sys.stdout.write(json.dumps(reply) + "\n")
    sys.stdout.flush()

# Simulate a misbehaving MCP server that hangs after stdin EOF instead of exiting cleanly.
time.sleep(60)
`
	if err := os.WriteFile(proxyScript, []byte(pyCode), 0o644); err != nil {
		t.Fatalf("write stateful_mcp.py: %v", err)
	}

	binPath := sharedTestBinary(t)
	proxyCmd := exec.Command(binPath, "proxy", "python3", "-u", proxyScript, proxyPidFile, childPidFile)
	proxyCmd.Env = append(os.Environ(), "GEMINI_MAC_CONTROL_SOCKET="+sockPath)
	stdinW, err := proxyCmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdoutR, err := proxyCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := proxyCmd.Start(); err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	defer func() {
		if proxyCmd.Process != nil {
			_ = proxyCmd.Process.Kill()
		}
	}()

	outScanner := bufio.NewReaderSize(stdoutR, 256*1024)
	bigPayload := "HEAD_TOKEN_12345" + strings.Repeat("A", 140*1024) + "TAIL_TOKEN_67890"
	for turn := 1; turn <= 3; turn++ {
		frame, _ := json.Marshal(map[string]any{"id": turn, "payload": bigPayload})
		if _, err := stdinW.Write(append(frame, '\n')); err != nil {
			t.Fatalf("write frame %d: %v", turn, err)
		}
		replyLine, err := outScanner.ReadString('\n')
		if err != nil {
			t.Fatalf("read reply %d: %v", turn, err)
		}
		var parsedReply struct {
			ID      int    `json:"id"`
			Turn    int    `json:"turn"`
			EchoLen int    `json:"echo_len"`
			Digest  string `json:"digest"`
		}
		if err := json.Unmarshal([]byte(replyLine), &parsedReply); err != nil {
			t.Fatalf("unmarshal large frame reply %d: %v\nraw=%s", turn, err, replyLine)
		}
		if parsedReply.Turn != turn || parsedReply.EchoLen != len(bigPayload) || parsedReply.Digest != "HEAD_TOKEN_12345...TAIL_TOKEN_67890" {
			t.Fatalf("unexpected large frame reply on turn %d: %+v", turn, parsedReply)
		}
	}

	srvPIDBytes, err := os.ReadFile(proxyPidFile)
	if err != nil {
		t.Fatalf("read proxy_server.pid: %v", err)
	}
	chPIDBytes, err := os.ReadFile(childPidFile)
	if err != nil {
		t.Fatalf("read proxy_child.pid: %v", err)
	}
	srvPID, _ := strconv.Atoi(strings.TrimSpace(string(srvPIDBytes)))
	chPID, _ := strconv.Atoi(strings.TrimSpace(string(chPIDBytes)))

	// Abruptly kill the client proxy CLI (simulating MCP host crash/disconnect).
	_ = stdinW.Close()
	_ = proxyCmd.Process.Kill()
	_ = proxyCmd.Wait()

	// Daemon must detect clientDone and reap both the hung Python server AND its child within ~5s.
	for _, pid := range []int{srvPID, chPID} {
		reaped := false
		for i := 0; i < 60; i++ {
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				reaped = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !reaped {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("proxied MCP process pid=%d leaked after abrupt client disconnect", pid)
		}
	}
}
