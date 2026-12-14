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
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func buildProxyCommand(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func resolveBinaryInEnv(name string, env []string) string {
	if strings.ContainsRune(name, '/') {
		return name
	}
	var pathVal string
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			pathVal = kv[len("PATH="):]
			break
		}
	}
	for _, dir := range strings.Split(pathVal, ":") {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && (info.Mode().Perm()&0o111 != 0) {
			return cand
		}
	}
	return name
}

func writeJSONLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

func handleProxyOpen(conn net.Conn, reader *bufio.Reader, req daemonRequest) {
	if len(req.ProxyArgs) == 0 || strings.TrimSpace(req.ProxyArgs[0]) == "" {
		_ = writeJSONLine(conn, daemonResponse{OK: false, Error: "Missing non-empty 'proxy_args'"})
		return
	}

	cwd := expandHome(req.Cwd)
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		_ = writeJSONLine(conn, daemonResponse{OK: false, Error: fmt.Sprintf("Working directory does not exist: %s", cwd)})
		return
	}

	env := buildHostEnv(req.Env)
	binPath := resolveBinaryInEnv(req.ProxyArgs[0], env)
	cmd := exec.Command(binPath, req.ProxyArgs[1:]...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 1500 * time.Millisecond

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		_ = writeJSONLine(conn, daemonResponse{OK: false, Error: fmt.Sprintf("Failed to create stdin pipe: %v", err)})
		return
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = writeJSONLine(conn, daemonResponse{OK: false, Error: fmt.Sprintf("Failed to create stdout pipe: %v", err)})
		return
	}

	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = writeJSONLine(conn, daemonResponse{OK: false, Error: fmt.Sprintf("Failed to start proxy target: %v", err)})
		return
	}

	pgid := cmd.Process.Pid
	if err := writeJSONLine(conn, daemonResponse{OK: true, PID: pgid, Cwd: cwd}); err != nil {
		killProcessGroup(pgid)
		_ = cmd.Wait()
		return
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		_, _ = io.Copy(stdinPipe, reader)
		_ = stdinPipe.Close()
	}()

	var outWg sync.WaitGroup
	outWg.Add(1)
	go func() {
		defer outWg.Done()
		_, _ = io.Copy(conn, stdoutPipe)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()

	select {
	case <-waitCh:
		// Target exited on its own; wait for stdout drain.
		outWg.Wait()
	case <-clientDone:
		// Client closed its write side; allow graceful drain before terminating.
		select {
		case <-waitCh:
			outWg.Wait()
		case <-time.After(2 * time.Second):
			killProcessGroup(pgid)
			select {
			case <-waitCh:
			case <-time.After(2 * time.Second):
				forceKillProcessGroup(pgid)
				<-waitCh
			}
			outWg.Wait()
		}
	}
}

func runProxy(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: gemini-mac-control proxy <cmd> [args...]")
		return 2
	}

	sockPath := defaultSocketPath()
	if _, err := os.Stat(sockPath); err != nil {
		fmt.Fprintf(os.Stderr, "gemini-mac-control daemon socket not found at %s. Start it on the host with: %s\n", sockPath, installHint)
		return 1
	}

	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot connect to gemini-mac-control daemon at %s: %v\n", sockPath, err)
		return 1
	}
	defer conn.Close()

	cwd, _ := os.Getwd()
	handshake := daemonRequest{
		ProxyOpen: true,
		ProxyArgs: args,
		Cwd:       cwd,
	}
	if err := writeJSONLine(conn, handshake); err != nil {
		fmt.Fprintf(os.Stderr, "proxy handshake write failed: %v\n", err)
		return 1
	}

	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(os.Stderr, "proxy handshake read failed: %v\n", err)
		return 1
	}
	line = bytes.TrimSpace(line)
	var resp daemonResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		fmt.Fprintf(os.Stderr, "invalid proxy handshake response: %v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "proxy start failed: %s\n", resp.Error)
		return 1
	}

	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()

	_, _ = io.Copy(os.Stdout, reader)
	return 0
}
