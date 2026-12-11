package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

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
	binPath := filepath.Join(tmpDir, "gemini-mac-control-testbin")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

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
	for i := 0; i < 30; i++ {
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
	binPath := filepath.Join(tmpDir, "gemini-mac-control-testbin")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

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
	binPath := filepath.Join(tmpDir, "gemini-mac-control-testbin")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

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
}
