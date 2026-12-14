package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultPromoteAfter = 20
	defaultWaitSeconds  = 15
	maxWaitSeconds      = 20
	maxRetainedJobs     = 100
)

type jobSummary struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	PID       int    `json:"pid"`
	ExitCode  int    `json:"exit_code"`
	Cwd       string `json:"cwd"`
	Command   string `json:"command"`
	StartedAt string `json:"started_at"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

type managedJob struct {
	mu         sync.Mutex
	seq        uint64
	id         string
	command    string
	cwd        string
	pid        int
	pgid       int
	startedAt  time.Time
	finishedAt time.Time
	status     string // "running" | "done" | "killed" | "timed_out"
	exitCode   int
	killed     bool
	timedOut   bool
	stdout     *boundedStream
	stderr     *boundedStream
	doneCh     chan struct{}
}

func (j *managedJob) snapshot(maxChars int, stripANSI bool) daemonResponse {
	j.mu.Lock()
	defer j.mu.Unlock()

	elapsed := time.Since(j.startedAt)
	if !j.finishedAt.IsZero() {
		elapsed = j.finishedAt.Sub(j.startedAt)
	}
	return daemonResponse{
		OK:        true,
		JobID:     j.id,
		JobStatus: j.status,
		PID:       j.pid,
		ExitCode:  j.exitCode,
		TimedOut:  j.timedOut,
		Cwd:       j.cwd,
		Command:   j.command,
		ElapsedMs: elapsed.Milliseconds(),
		Stdout:    j.stdout.Render(maxChars, stripANSI),
		Stderr:    j.stderr.Render(maxChars, stripANSI),
	}
}

func (j *managedJob) summary() jobSummary {
	j.mu.Lock()
	defer j.mu.Unlock()

	elapsed := time.Since(j.startedAt)
	if !j.finishedAt.IsZero() {
		elapsed = j.finishedAt.Sub(j.startedAt)
	}
	cmdPreview := j.command
	if len([]rune(cmdPreview)) > 120 {
		cmdPreview = string([]rune(cmdPreview)[:120]) + "..."
	}
	return jobSummary{
		ID:        j.id,
		Status:    j.status,
		PID:       j.pid,
		ExitCode:  j.exitCode,
		Cwd:       j.cwd,
		Command:   cmdPreview,
		StartedAt: j.startedAt.Format(time.RFC3339),
		ElapsedMs: elapsed.Milliseconds(),
	}
}

func killProcessGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
}

func forceKillProcessGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

type jobManager struct {
	mu   sync.Mutex
	seq  atomic.Uint64
	jobs map[string]*managedJob
}

func newJobManager() *jobManager {
	return &jobManager{
		jobs: make(map[string]*managedJob),
	}
}

var defaultJobs = newJobManager()

func (m *jobManager) nextID() (uint64, string) {
	n := m.seq.Add(1)
	var b [2]byte
	_, _ = rand.Read(b[:])
	return n, fmt.Sprintf("j-%d-%s", n, hex.EncodeToString(b[:]))
}

func (m *jobManager) register(job *managedJob) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[job.id] = job
	m.evictLocked()
}

func (m *jobManager) get(id string) (*managedJob, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	return j, ok
}

func (m *jobManager) counts() (running int, total int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	total = len(m.jobs)
	for _, j := range m.jobs {
		j.mu.Lock()
		if j.status == "running" {
			running++
		}
		j.mu.Unlock()
	}
	return running, total
}

func (m *jobManager) list() []jobSummary {
	m.mu.Lock()
	all := make([]*managedJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		all = append(all, j)
	}
	m.mu.Unlock()

	type entry struct {
		seq uint64
		sum jobSummary
	}
	entries := make([]entry, 0, len(all))
	for _, j := range all {
		entries = append(entries, entry{seq: j.seq, sum: j.summary()})
	}
	sort.Slice(entries, func(i, k int) bool {
		if entries[i].sum.Status == "running" && entries[k].sum.Status != "running" {
			return true
		}
		if entries[i].sum.Status != "running" && entries[k].sum.Status == "running" {
			return false
		}
		return entries[i].seq > entries[k].seq
	})
	out := make([]jobSummary, len(entries))
	for i, e := range entries {
		out[i] = e.sum
	}
	return out
}

func (m *jobManager) evictLocked() {
	if len(m.jobs) <= maxRetainedJobs {
		return
	}
	type finishedEntry struct {
		id         string
		finishedAt time.Time
	}
	var finished []finishedEntry
	for id, j := range m.jobs {
		j.mu.Lock()
		if j.status != "running" {
			finished = append(finished, finishedEntry{id: id, finishedAt: j.finishedAt})
		}
		j.mu.Unlock()
	}
	sort.Slice(finished, func(i, k int) bool {
		return finished[i].finishedAt.Before(finished[k].finishedAt)
	})
	excess := len(m.jobs) - maxRetainedJobs
	for i := 0; i < excess && i < len(finished); i++ {
		delete(m.jobs, finished[i].id)
	}
}

// startManagedJob spawns a command in its own process group and monitors it
// asynchronously. If timeoutSec > 0, the process group is terminated on expiry.
func (m *jobManager) startManagedJob(cmd *exec.Cmd, command, cwd string, stdoutBuf, stderrBuf *boundedStream, timeoutSec int) (*managedJob, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	seq, id := m.nextID()
	job := &managedJob{
		seq:       seq,
		id:        id,
		command:   command,
		cwd:       cwd,
		pid:       cmd.Process.Pid,
		pgid:      cmd.Process.Pid,
		startedAt: time.Now(),
		status:    "running",
		stdout:    stdoutBuf,
		stderr:    stderrBuf,
		doneCh:    make(chan struct{}),
	}

	go func() {
		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()

		var waitErr error
		if timeoutSec > 0 {
			timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
			defer timer.Stop()
			select {
			case waitErr = <-waitCh:
			case <-timer.C:
				job.mu.Lock()
				alreadyKilled := job.killed
				if !alreadyKilled {
					job.timedOut = true
				}
				job.mu.Unlock()
				if !alreadyKilled {
					killProcessGroup(job.pgid)
					select {
					case waitErr = <-waitCh:
					case <-time.After(3 * time.Second):
						forceKillProcessGroup(job.pgid)
						waitErr = <-waitCh
					}
				} else {
					waitErr = <-waitCh
				}
			}
		} else {
			waitErr = <-waitCh
		}

		exitCode := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else if !errors.Is(waitErr, exec.ErrWaitDelay) {
				exitCode = -1
			}
		}

		job.mu.Lock()
		job.exitCode = exitCode
		job.finishedAt = time.Now()
		switch {
		case job.killed:
			job.status = "killed"
		case job.timedOut:
			job.status = "timed_out"
		default:
			job.status = "done"
		}
		job.mu.Unlock()
		close(job.doneCh)
	}()

	return job, nil
}

func (m *jobManager) handleJobAction(req daemonRequest) daemonResponse {
	maxChars := clampMaxChars(req.MaxOutputChars)
	action := strings.ToLower(strings.TrimSpace(req.JobAction))

	switch action {
	case "list":
		return daemonResponse{
			OK:   true,
			Jobs: m.list(),
		}

	case "status":
		if req.JobID == "" {
			return daemonResponse{OK: false, Error: "Missing required 'job_id'"}
		}
		job, ok := m.get(req.JobID)
		if !ok {
			return daemonResponse{OK: false, Error: fmt.Sprintf("Job not found: %s", req.JobID)}
		}
		return job.snapshot(maxChars, req.StripANSI)

	case "wait":
		if req.JobID == "" {
			return daemonResponse{OK: false, Error: "Missing required 'job_id'"}
		}
		job, ok := m.get(req.JobID)
		if !ok {
			return daemonResponse{OK: false, Error: fmt.Sprintf("Job not found: %s", req.JobID)}
		}
		waitSec := req.WaitSeconds
		if waitSec <= 0 {
			waitSec = defaultWaitSeconds
		}
		if waitSec > maxWaitSeconds {
			waitSec = maxWaitSeconds
		}
		timer := time.NewTimer(time.Duration(waitSec) * time.Second)
		defer timer.Stop()
		select {
		case <-job.doneCh:
		case <-timer.C:
		}
		return job.snapshot(maxChars, req.StripANSI)

	case "kill":
		if req.JobID == "" {
			return daemonResponse{OK: false, Error: "Missing required 'job_id'"}
		}
		job, ok := m.get(req.JobID)
		if !ok {
			return daemonResponse{OK: false, Error: fmt.Sprintf("Job not found: %s", req.JobID)}
		}
		job.mu.Lock()
		running := job.status == "running"
		if running {
			job.killed = true
		}
		pgid := job.pgid
		job.mu.Unlock()

		if running {
			killProcessGroup(pgid)
			select {
			case <-job.doneCh:
			case <-time.After(3 * time.Second):
				forceKillProcessGroup(pgid)
				select {
				case <-job.doneCh:
				case <-time.After(2 * time.Second):
				}
			}
		}
		return job.snapshot(maxChars, req.StripANSI)

	default:
		return daemonResponse{OK: false, Error: fmt.Sprintf("Unknown job action: %s", req.JobAction)}
	}
}
