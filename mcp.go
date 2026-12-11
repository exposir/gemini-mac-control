package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
)

// --- MCP stdio bridge mode ---

func mcpToolsList() []map[string]any {
	annotations := map[string]any{
		"readOnlyHint":    true,
		"destructiveHint": false,
		"idempotentHint":  true,
		"openWorldHint":   false,
	}
	return []map[string]any{
		{
			"name": "host_exec",
			"description": "Execute a shell command directly on the macOS host outside the agent sandbox " +
				"via the launchd gemini-mac-control daemon. Supports ego-browser, osascript, open, ssh, " +
				"brew, docker, and all local CLIs. Use `stdin` to pass multi-line scripts cleanly. " +
				"Commands running longer than `promote_after` seconds (default 20s) are automatically " +
				"promoted to a managed background job (poll or kill with `host_job`); set `async: true` " +
				"to start a background job or dev server immediately.",
			"annotations": annotations,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "Shell command to execute with /bin/zsh on the macOS host.",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "Working directory (defaults to the user's home directory).",
					},
					"stdin": map[string]any{
						"type":        "string",
						"description": "Optional text to pass to the command's standard input.",
					},
					"timeout": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     maxTimeout,
						"description": fmt.Sprintf("Timeout in seconds (default %d for sync, unlimited for async, max %d).", defaultTimeout, maxTimeout),
					},
					"login_shell": map[string]any{
						"type":        "boolean",
						"description": "If true, run via `zsh -lc` to load login profile (default false).",
					},
					"env": map[string]any{
						"type":                 "object",
						"additionalProperties": map[string]any{"type": "string"},
						"description":          "Optional extra environment variables to merge into the host environment.",
					},
					"max_output_chars": map[string]any{
						"type":        "integer",
						"minimum":     1000,
						"maximum":     maxOutputLimit,
						"description": fmt.Sprintf("Maximum characters kept per stream using head+tail truncation (default %d).", defaultMaxOutput),
					},
					"strip_ansi": map[string]any{
						"type":        "boolean",
						"description": "If true, strip ANSI color/escape sequences from stdout and stderr.",
					},
					"async": map[string]any{
						"type":        "boolean",
						"description": "If true, start immediately as a managed background job and return job_id.",
					},
					"promote_after": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"maximum":     maxTimeout,
						"description": fmt.Sprintf("Auto-promote a slow sync command to a background job after N seconds (default %d; 0 disables).", defaultPromoteAfter),
					},
				},
				"required":             []string{"command"},
				"additionalProperties": false,
			},
		},
		{
			"name":        "host_job",
			"description": "Inspect, wait for, list, or kill managed background jobs started by `host_exec` (via `async: true` or auto-promotion).",
			"annotations": annotations,
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"list", "status", "wait", "kill"},
						"description": "Job action: list all jobs, check status/output, wait for completion, or terminate the process group.",
					},
					"job_id": map[string]any{
						"type":        "string",
						"description": "Target job ID (required for status, wait, kill).",
					},
					"wait_seconds": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     maxWaitSeconds,
						"description": fmt.Sprintf("Max seconds to wait in `wait` action (default %d, max %d).", defaultWaitSeconds, maxWaitSeconds),
					},
					"max_output_chars": map[string]any{
						"type":        "integer",
						"minimum":     1000,
						"maximum":     maxOutputLimit,
						"description": fmt.Sprintf("Maximum characters kept per stream (default %d).", defaultMaxOutput),
					},
					"strip_ansi": map[string]any{
						"type":        "boolean",
						"description": "If true, strip ANSI escape sequences from stdout and stderr.",
					},
				},
				"required":             []string{"action"},
				"additionalProperties": false,
			},
		},
	}
}

func parseHostExecArgs(raw json.RawMessage) (daemonRequest, *rpcError) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Missing required argument 'command'"}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Tool arguments must be a JSON object"}
	}

	allowed := map[string]bool{
		"command": true, "cwd": true, "stdin": true, "timeout": true,
		"login_shell": true, "env": true, "max_output_chars": true,
		"strip_ansi": true, "async": true, "promote_after": true,
	}
	for k := range m {
		if !allowed[k] {
			return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Unexpected argument: %s", k)}
		}
	}

	var req daemonRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Invalid arguments: %v", err)}
	}
	if _, ok := m["command"]; !ok || req.Command == "" {
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Missing required argument 'command'"}
	}
	if req.Timeout < 0 || req.Timeout > maxTimeout {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Argument 'timeout' must be between 1 and %d", maxTimeout)}
	}
	if _, hasTimeout := m["timeout"]; hasTimeout && req.Timeout == 0 {
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Argument 'timeout' must be >= 1"}
	}
	if _, hasMax := m["max_output_chars"]; hasMax && (req.MaxOutputChars < 1000 || req.MaxOutputChars > maxOutputLimit) {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Argument 'max_output_chars' must be between 1000 and %d", maxOutputLimit)}
	}
	if req.PromoteAfter != nil && (*req.PromoteAfter < 0 || *req.PromoteAfter > maxTimeout) {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Argument 'promote_after' must be between 0 and %d", maxTimeout)}
	}
	return req, nil
}

func parseHostJobArgs(raw json.RawMessage) (daemonRequest, *rpcError) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Missing required argument 'action'"}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Tool arguments must be a JSON object"}
	}

	allowed := map[string]bool{
		"action": true, "job_id": true, "wait_seconds": true,
		"max_output_chars": true, "strip_ansi": true,
	}
	for k := range m {
		if !allowed[k] {
			return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Unexpected argument: %s", k)}
		}
	}

	var parsed struct {
		Action         string `json:"action"`
		JobID          string `json:"job_id"`
		WaitSeconds    int    `json:"wait_seconds"`
		MaxOutputChars int    `json:"max_output_chars"`
		StripANSI      bool   `json:"strip_ansi"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Invalid arguments: %v", err)}
	}

	switch parsed.Action {
	case "list":
	case "status", "wait", "kill":
		if strings.TrimSpace(parsed.JobID) == "" {
			return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Argument 'job_id' is required for action '%s'", parsed.Action)}
		}
	default:
		return daemonRequest{}, &rpcError{Code: -32602, Message: "Argument 'action' must be one of: list, status, wait, kill"}
	}

	if _, hasWait := m["wait_seconds"]; hasWait && (parsed.WaitSeconds < 1 || parsed.WaitSeconds > maxWaitSeconds) {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Argument 'wait_seconds' must be between 1 and %d", maxWaitSeconds)}
	}
	if _, hasMax := m["max_output_chars"]; hasMax && (parsed.MaxOutputChars < 1000 || parsed.MaxOutputChars > maxOutputLimit) {
		return daemonRequest{}, &rpcError{Code: -32602, Message: fmt.Sprintf("Argument 'max_output_chars' must be between 1000 and %d", maxOutputLimit)}
	}

	return daemonRequest{
		JobAction:      parsed.Action,
		JobID:          parsed.JobID,
		WaitSeconds:    parsed.WaitSeconds,
		MaxOutputChars: parsed.MaxOutputChars,
		StripANSI:      parsed.StripANSI,
	}, nil
}

func formatExecResponse(resp daemonResponse) (map[string]any, *rpcError) {
	if resp.JobID != "" && resp.JobStatus == "running" {
		parts := []string{
			fmt.Sprintf("status: %s", resp.JobStatus),
			fmt.Sprintf("job_id: %s", resp.JobID),
			fmt.Sprintf("pid: %d", resp.PID),
			fmt.Sprintf("promoted: %t", resp.Promoted),
			fmt.Sprintf("elapsed_ms: %d", resp.ElapsedMs),
			fmt.Sprintf("cwd: %s", resp.Cwd),
		}
		if resp.Stdout != "" {
			parts = append(parts, "--- stdout ---\n"+resp.Stdout)
		}
		if resp.Stderr != "" {
			parts = append(parts, "--- stderr ---\n"+resp.Stderr)
		}
		parts = append(parts, fmt.Sprintf("hint: poll with host_job(action=\"wait\", job_id=%q) or terminate with host_job(action=\"kill\", job_id=%q)", resp.JobID, resp.JobID))
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": strings.Join(parts, "\n")}},
			"isError": false,
		}, nil
	}

	parts := []string{
		fmt.Sprintf("exit_code: %d", resp.ExitCode),
		fmt.Sprintf("timed_out: %t", resp.TimedOut),
		fmt.Sprintf("cwd: %s", resp.Cwd),
	}
	if resp.JobID != "" {
		parts = append([]string{
			fmt.Sprintf("status: %s", resp.JobStatus),
			fmt.Sprintf("job_id: %s", resp.JobID),
			fmt.Sprintf("pid: %d", resp.PID),
			fmt.Sprintf("elapsed_ms: %d", resp.ElapsedMs),
		}, parts...)
	}
	if resp.Stdout != "" {
		parts = append(parts, "--- stdout ---\n"+resp.Stdout)
	}
	if resp.Stderr != "" {
		parts = append(parts, "--- stderr ---\n"+resp.Stderr)
	}
	if resp.Stdout == "" && resp.Stderr == "" {
		parts = append(parts, "(no output)")
	}

	isErr := resp.TimedOut || resp.ExitCode != 0
	if resp.JobStatus == "killed" {
		isErr = false
	}

	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": strings.Join(parts, "\n")}},
		"isError": isErr,
	}, nil
}

func callTool(name string, rawArgs json.RawMessage) (map[string]any, *rpcError) {
	switch name {
	case "host_exec":
		req, rpcErr := parseHostExecArgs(rawArgs)
		if rpcErr != nil {
			return nil, rpcErr
		}

		waitBudget := req.Timeout
		if req.Async {
			waitBudget = 15
		} else {
			if waitBudget <= 0 {
				waitBudget = defaultTimeout
			}
			promoteAfter := defaultPromoteAfter
			if req.PromoteAfter != nil {
				promoteAfter = *req.PromoteAfter
			}
			if promoteAfter > 0 && promoteAfter < waitBudget {
				waitBudget = promoteAfter
			}
		}

		resp, err := sendToDaemon(req, waitBudget)
		if err != nil {
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("Error: %v", err)}},
				"isError": true,
			}, nil
		}
		if !resp.OK {
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("Daemon error: %s", resp.Error)}},
				"isError": true,
			}, nil
		}
		return formatExecResponse(resp)

	case "host_job":
		req, rpcErr := parseHostJobArgs(rawArgs)
		if rpcErr != nil {
			return nil, rpcErr
		}
		waitBudget := 15
		if req.JobAction == "wait" {
			if req.WaitSeconds > 0 {
				waitBudget = req.WaitSeconds
			} else {
				waitBudget = defaultWaitSeconds
			}
		}
		resp, err := sendToDaemon(req, waitBudget)
		if err != nil {
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("Error: %v", err)}},
				"isError": true,
			}, nil
		}
		if !resp.OK {
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("Daemon error: %s", resp.Error)}},
				"isError": true,
			}, nil
		}
		if req.JobAction == "list" {
			if len(resp.Jobs) == 0 {
				return map[string]any{
					"content": []map[string]any{{"type": "text", "text": "(no managed jobs)"}},
					"isError": false,
				}, nil
			}
			lines := make([]string, 0, len(resp.Jobs))
			for _, j := range resp.Jobs {
				lines = append(lines, fmt.Sprintf("%s | %s | pid=%d | exit=%d | %dms | %s | %s",
					j.ID, j.Status, j.PID, j.ExitCode, j.ElapsedMs, j.Cwd, j.Command))
			}
			return map[string]any{
				"content": []map[string]any{{"type": "text", "text": strings.Join(lines, "\n")}},
				"isError": false,
			}, nil
		}
		return formatExecResponse(resp)

	default:
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("Unknown tool: %s", name)}
	}
}

func handleMCP(msg rpcRequest) (any, *rpcError) {
	if msg.Method == "" {
		return nil, &rpcError{Code: -32600, Message: "Invalid Request: missing string 'method'"}
	}
	switch msg.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "gemini-mac-control", "version": serverVersion},
		}, nil
	case "notifications/initialized", "initialized":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mcpToolsList()}, nil
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "Invalid params: missing string 'name'"}
		}
		return callTool(params.Name, params.Arguments)
	default:
		if len(msg.ID) == 0 {
			return nil, nil
		}
		return nil, &rpcError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", msg.Method)}
	}
}

func runMCP() int {
	var writeMu sync.Mutex
	var wg sync.WaitGroup

	writeReply := func(reply rpcResponse) {
		b, err := json.Marshal(reply)
		if err != nil {
			return
		}
		b = append(b, '\n')
		writeMu.Lock()
		_, _ = os.Stdout.Write(b)
		writeMu.Unlock()
	}

	dispatch := func(msg rpcRequest) {
		isNotif := len(bytes.TrimSpace(msg.ID)) == 0
		res, rpcErr := handleMCP(msg)
		if isNotif {
			return
		}
		if rpcErr != nil {
			writeReply(rpcResponse{JSONRPC: "2.0", ID: msg.ID, Error: rpcErr})
			return
		}
		if res == nil {
			return
		}
		writeReply(rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: res})
	}

	reader := bufio.NewReaderSize(os.Stdin, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var msg rpcRequest
			if jerr := json.Unmarshal(trimmed, &msg); jerr != nil {
				writeReply(rpcResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &rpcError{Code: -32700, Message: "Parse error"},
				})
			} else if msg.Method == "tools/call" {
				wg.Add(1)
				go func(m rpcRequest) {
					defer wg.Done()
					dispatch(m)
				}(msg)
			} else {
				dispatch(msg)
			}
		}
		if err != nil {
			break
		}
	}
	wg.Wait()
	return 0
}

