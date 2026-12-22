// Package fakehost provides a real MCP server for tests of Frosty's single-stage
// pipelines. Only the model is scripted. Verification executes trusted test commands.
package fakehost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v3"

	sf "github.com/bketelsen/frosty/internal/stageflow"
)

// Script is called once per attempt, potentially concurrently across runs.
// It should honor cancellation and treat Request as read-only.
type Script func(context.Context, Step) sf.Envelope

// Step supplies absolute checkout and artifact paths for one invocation.
type Step struct {
	Request                                          sf.StartRequest
	RunID, StageID, Checkout, Workspace, ArtifactDir string
	Attempt                                          int
}

type Host struct {
	root, workspaces string
	ctx              context.Context
	script           Script
	server           *mcp.Server
	wg               sync.WaitGroup

	mu            sync.Mutex
	nextGate      object
	answers       []object
	bearer        string
	starts        []sf.StartRequest
	lookups       []RunLookup
	runs          map[string]*run
	reject        *sf.Rejection
	plainError    string
	nextCreated   time.Time
	lose, timeout bool
	loseAnswer    bool
	waits, inits  int
	deleted       []string
	restarted     chan struct{}
}

type object = map[string]any

type run struct {
	gate        object
	step        Step
	created     string
	stage       stage
	stageStatus string
	stageCost   any
	stageUsage  any
	stopped     chan struct{}
	cancel      context.CancelFunc
	done        chan struct{}
	status      string
	attempts    []object
	envelope    *sf.Envelope
	reason      string
}

type stage struct {
	ID     string
	Verify []struct{ ID, Type, Run string }
	IO     struct {
		Output struct{ Schema *jsonschema.Schema }
	}
	output *jsonschema.Resolved
	Repair struct {
		Mode   string
		Max    int    `json:"max_attempts"`
		Safety string `json:"retry_safety"`
	} `json:"on_verify_fail"`
}

func New(t testing.TB, root string, script Script) (string, *Host) {
	t.Helper()
	h := &Host{
		root: root, workspaces: t.TempDir(), ctx: t.Context(), script: script,
		runs: make(map[string]*run), restarted: make(chan struct{}),
	}
	h.server = mcp.NewServer(&mcp.Implementation{Name: "fakehost", Version: "1"}, nil)
	for _, name := range []string{"start_run", "get_run", "wait_run", "get_stage", "run_files", "cancel_run", "list_waiting", "answer_gate"} {
		h.server.AddTool(&mcp.Tool{Name: name, InputSchema: object{"type": "object"}}, h.call)
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		h.mu.Lock()
		h.inits++
		h.mu.Unlock()
		return h.server
	}, &mcp.StreamableHTTPOptions{JSONResponse: true})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodPost && r.Method != http.MethodDelete) || r.RequestURI != "/mcp" {
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		token, lose := h.bearer, h.lose || h.loseAnswer
		h.mu.Unlock()
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			h.mu.Lock()
			h.deleted = append(h.deleted, r.Header.Get("Mcp-Session-Id"))
			h.mu.Unlock()
			handler.ServeHTTP(w, r)
			return
		}
		// Let the SDK finish dispatching the mutation before dropping its HTTP
		// response. Initialization and concurrent requests still get replies.
		if lose {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
			var msg struct{ Params struct{ Name string } }
			if json.Unmarshal(body, &msg) == nil {
				h.mu.Lock()
				drop := false
				switch msg.Params.Name {
				case "start_run":
					drop, h.lose = h.lose, false
				case "answer_gate":
					drop, h.loseAnswer = h.loseAnswer, false
				}
				h.mu.Unlock()
				if drop {
					handler.ServeHTTP(httptest.NewRecorder(), r)
					panic(http.ErrAbortHandler)
				}
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		srv.Close()
		h.Restart()
		h.wg.Wait()
	})
	return srv.URL + "/mcp", h
}

func (h *Host) LoseNextAnswerReply()       { h.mu.Lock(); defer h.mu.Unlock(); h.loseAnswer = true }
func (h *Host) ForgetRun(id string)        { h.mu.Lock(); defer h.mu.Unlock(); delete(h.runs, id) }
func (h *Host) GateNext(p object)          { h.mu.Lock(); defer h.mu.Unlock(); h.nextGate = p }
func (h *Host) Answers() []object          { h.mu.Lock(); defer h.mu.Unlock(); return slices.Clone(h.answers) }
func (h *Host) RequireBearer(token string) { h.mu.Lock(); defer h.mu.Unlock(); h.bearer = token }
func (h *Host) Starts() []sf.StartRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.starts)
}

type RunLookup struct{ Since, Pipeline string }

func (h *Host) Lookups() []RunLookup {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.lookups)
}

func (h *Host) DeletedSessions() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.deleted)
}

func (h *Host) SetNextCreatedAt(at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextCreated = at
}

func (h *Host) PlainErrorNext(message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plainError = message
}

func (h *Host) RejectNext(r sf.Rejection) { h.mu.Lock(); defer h.mu.Unlock(); h.reject = &r }
func (h *Host) LoseNextStartReply()       { h.mu.Lock(); defer h.mu.Unlock(); h.lose = true }

// TimeoutNextWait simulates a timeout with an abbreviated run projection.
func (h *Host) TimeoutNextWait()     { h.mu.Lock(); defer h.mu.Unlock(); h.timeout = true }
func (h *Host) WaitCount() int       { h.mu.Lock(); defer h.mu.Unlock(); return h.waits }
func (h *Host) Initializations() int { h.mu.Lock(); defer h.mu.Unlock(); return h.inits }
func (h *Host) CancelReason(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.runs[id]; r != nil {
		return r.reason
	}
	return ""
}

// Restart expires sessions and interrupts active stages. Runs remain running
// until explicitly resumed or cancelled, just as on a Host without auto-resume.
func (h *Host) Restart() {
	h.mu.Lock()
	for _, r := range h.runs {
		if r.stageStatus == "running" {
			r.stageStatus = "interrupted"
			r.cancel()
		}
	}
	close(h.restarted)
	h.restarted = make(chan struct{})
	h.mu.Unlock()
	for s := range h.server.Sessions() {
		s.Close()
	}
}

// Resume runs the interrupted stage again on the existing checkout.
func (h *Host) Resume(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.runs[id]
	if r == nil || r.stageStatus != "interrupted" {
		return false
	}
	h.launch(r)
	return true
}

func result(value any) (*mcp.CallToolResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	_, failed := value.(*sf.Rejection)
	return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil
}

func fail(message string, status int) (*mcp.CallToolResult, error) {
	return result(&sf.Rejection{Message: message, Status: status})
}

func (h *Host) call(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.plainError != "" {
		message := h.plainError
		h.plainError = ""
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}, nil
	}
	if req.Params.Name == "start_run" {
		return h.start(req.Params.Arguments)
	}
	var args struct {
		RunID, StageID, View, Path, Reason, Until, Detail string
		Answer                                            object
		Timeout                                           int `json:"timeout_ms"`
		Attempt                                           int
		Since, Pipeline                                   string
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return nil, err
	}
	if req.Params.Name == "get_run" && args.RunID == "" {
		h.lookups = append(h.lookups, RunLookup{args.Since, args.Pipeline})
		list := []object{}
		for id, r := range h.runs {
			if r.created >= args.Since && (args.Pipeline == "" || r.step.Request.Pipeline["id"] == args.Pipeline) {
				list = append(list, object{"run_id": id, "created_at": r.created, "task_id": r.step.Request.Task.ID, "status": r.status})
			}
		}
		return result(object{"runs": list})
	}
	r := h.runs[args.RunID]
	if r == nil {
		return fail("unknown run", 404)
	}
	switch req.Params.Name {
	case "get_run":
		out := r.projection()
		body, err := yaml.Marshal(r.step.Request.Task)
		if err != nil {
			return nil, err
		}
		out["run_manifest"] = object{
			"pipeline": object{"body": r.step.Request.Pipeline},
			"task":     object{"body": string(body), "bytes_sha256": fmt.Sprintf("%x", sha256.Sum256(body))},
		}
		return result(out)
	case "list_waiting":
		if r.gate == nil {
			return result(object{"waiting": []object{}})
		}
		if args.Detail != "full" {
			return fail("missing gate", 400)
		}
		return result(object{"waiting": []object{{"runId": args.RunID, "stageId": r.step.StageID, "pending_prompt": r.gate}}})
	case "answer_gate":
		if r.status != "waiting" || r.gate == nil || args.StageID != r.step.StageID || args.Answer["promptId"] != r.gate["id"] || args.Answer["kind"] != r.gate["kind"] {
			return fail("invalid gate", 400)
		}
		h.answers = append(h.answers, args.Answer)
		r.status, r.gate = "running", nil
		h.launch(r)
		return result(object{"ok": true})
	case "wait_run":
		if r.gate != nil && args.Until != "any" {
			return fail("gate requires any", 400)
		}
		if args.Timeout != 120000 || !slices.Contains([]string{"any", "waiting", "terminal"}, args.Until) {
			return fail("invalid wait", 400)
		}
		h.waits++
		abbreviated := h.timeout
		h.timeout = false
		reason := "already"
		// Fast-forward the long poll for an interrupted stage. No wait
		// predicate matches it while auto-resume is disabled.
		if abbreviated || r.stageStatus == "interrupted" {
			reason = "timeout"
		} else if r.status == "running" {
			restarted := h.restarted
			h.mu.Unlock()
			select {
			case <-restarted:
				reason = "timeout"
			case <-r.done:
				reason = "terminal"
			case <-time.After(time.Duration(args.Timeout) * time.Millisecond):
				reason = "timeout"
			case <-ctx.Done():
				reason = "cancelled"
			case <-h.ctx.Done():
				reason = "shutdown"
			}
			h.mu.Lock()
			if reason == "shutdown" {
				return result(&sf.Rejection{Message: "Host is shutting down", Code: "host_shutting_down", Status: 503})
			}
			if reason == "cancelled" {
				return nil, ctx.Err()
			}
		}
		projection := r.projection()
		if abbreviated {
			delete(projection, "stages")
		}
		return result(object{"reason": reason, "until": args.Until, "elapsed_ms": 0, "run": projection})
	case "get_stage":
		if args.StageID != r.step.StageID {
			return fail("unknown stage", 404)
		}
		switch args.View {
		case "verification":
			return result(object{"run_id": args.RunID, "stage_id": args.StageID, "attempts": r.attempts})
		case "envelope":
			if r.envelope == nil || args.Attempt != len(r.attempts) {
				return fail("no envelope", 404)
			}
			return result(object{"runId": args.RunID, "stageId": args.StageID, "attempt": args.Attempt, "envelope": r.envelope})
		}
	case "run_files":
		if args.View != "artifact" || !filepath.IsLocal(args.Path) {
			return fail("bad artifact path", 400)
		}
		root, err := os.OpenRoot(r.step.Workspace)
		if err != nil {
			return fail("no workspace", 404)
		}
		defer root.Close()
		b, err := root.ReadFile(args.Path)
		if err != nil {
			return fail("missing artifact", 404)
		}
		if !utf8.Valid(b) {
			return fail("artifact is not UTF-8", 400)
		}
		return result(object{"runId": args.RunID, "path": args.Path, "content": string(b)})
	case "cancel_run":
		if args.Reason == "" {
			return fail("missing reason", 400)
		}
		if r.status != "running" && r.status != "waiting" {
			return fail("Run is "+r.status+" and cannot be cancelled", 409)
		}
		r.reason = args.Reason
		r.cancel()
		r.finish("cancelled")
		return result(object{"ok": true, "runId": args.RunID})
	}
	return fail("unsupported view", 400)
}

// SetStageCost supplies the raw cost_usd field on subsequent run reads.
func (h *Host) SetStageCost(runID string, value any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs[runID].stageCost = value
}

// SetStageUsage supplies the raw usage field on subsequent run reads.
func (h *Host) SetStageUsage(runID string, value any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs[runID].stageUsage = value
}

func (r *run) projection() object {
	st := object{"stage_id": r.step.StageID, "status": r.stageStatus, "envelope": r.envelope}
	if r.stageUsage != nil {
		st["usage"] = r.stageUsage
	}
	if r.stageCost != nil {
		st["cost_usd"] = r.stageCost
	}
	return object{"run_id": r.step.RunID, "project_root": r.step.Request.ProjectRoot, "task_id": r.step.Request.Task.ID, "status": r.status,
		"stages": []object{st}}
}

func (r *run) finish(status string) {
	r.status, r.stageStatus = status, status
	close(r.done)
}

func (h *Host) start(raw json.RawMessage) (*mcp.CallToolResult, error) {
	if h.reject != nil {
		rejection := h.reject
		h.reject = nil
		return result(rejection)
	}
	var req sf.StartRequest
	var def struct{ Pipeline struct{ Stages []stage } }
	if json.Unmarshal(raw, &req) != nil || json.Unmarshal(raw, &def) != nil || len(def.Pipeline.Stages) != 1 || req.Task.ID == "" || req.Pipeline["id"] == nil {
		return fail("invalid inline pipeline or task", 400)
	}
	st := def.Pipeline.Stages[0]
	if schema := st.IO.Output.Schema; schema != nil {
		var err error
		st.output, err = schema.Resolve(nil)
		if err != nil {
			return fail("invalid output schema", 400)
		}
	}
	if req.ProjectRoot != h.root || !filepath.IsLocal(req.Checkout) || !filepath.IsLocal(st.ID) {
		return fail("bad root, checkout or stage", 400)
	}
	checkout := filepath.Join(h.root, req.Checkout)
	actual, err := filepath.EvalSymlinks(checkout)
	if err != nil || actual != checkout {
		return fail("missing or symlinked checkout", 400)
	}
	for _, r := range h.runs {
		if r.status == "running" && r.step.Checkout == checkout {
			return fail("busy checkout", 409)
		}
	}
	id := fmt.Sprintf("run-%d", len(h.starts)+1)
	step := Step{Request: req, RunID: id, StageID: st.ID, Checkout: checkout, Workspace: filepath.Join(h.workspaces, id)}
	created := h.nextCreated
	h.nextCreated = time.Time{}
	if created.IsZero() {
		created = time.Now()
	}
	r := &run{step: step, stage: st, status: "running", created: created.UTC().Format("2006-01-02T15:04:05.000Z"), done: make(chan struct{})}
	h.starts = append(h.starts, req)
	h.runs[id] = r
	if h.nextGate != nil {
		r.gate, h.nextGate = h.nextGate, nil
		r.status, r.stageStatus = "waiting", "waiting_for_input"
		r.cancel = func() {}
	} else {
		h.launch(r)
	}
	return result(object{"runId": id, "project_root": h.root})
}

func (h *Host) launch(r *run) {
	ctx, cancel := context.WithCancel(h.ctx)
	previous, stopped := r.stopped, make(chan struct{})
	r.cancel, r.stopped, r.stageStatus = cancel, stopped, "running"
	first := len(r.attempts) + 1
	h.wg.Go(func() {
		defer close(stopped)
		defer cancel()
		// Don't allow two scripts to work on the same checkout during resume.
		if previous != nil {
			<-previous
		}
		h.execute(ctx, r, first)
	})
}

func (h *Host) execute(ctx context.Context, r *run, first int) {
	step, st := r.step, r.stage
	for step.Attempt = first; ctx.Err() == nil; step.Attempt++ {
		dir := filepath.Join(step.Workspace, "stages", st.ID, "attempts", fmt.Sprint(step.Attempt))
		step.ArtifactDir = filepath.Join(dir, "artifacts")
		env := sf.Envelope{Status: "success"}
		if err := os.MkdirAll(step.ArtifactDir, 0700); err != nil {
			env.Status = "failure"
		} else if h.script != nil {
			env = h.script(ctx, step)
		}
		checks := []object{}
		outcome, status := "not_run", "failed"
		if ctx.Err() != nil {
			return
		}
		if env.Status == "success" && (st.output == nil || st.output.Validate(env.Payload) == nil) {
			data, err := json.Marshal(env)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, "completion-candidate-envelope.json"), data, 0600)
			}
			if err == nil {
				outcome, status = "passed", "succeeded"
				for _, check := range st.Verify {
					if ctx.Err() != nil {
						return
					}
					evidence, passed := verify(ctx, step, check.Run)
					state := "passed"
					if !passed || check.Type != "command" {
						state, outcome, status = "failed", "failed", "failed"
					}
					checks = append(checks, object{"check_id": check.ID, "status": state, "evidence": evidence})
				}
			}
		}
		h.mu.Lock()
		if ctx.Err() != nil {
			h.mu.Unlock()
			return
		}
		r.attempts = append(r.attempts, object{"attempt": step.Attempt, "status": status, "verification_outcome": outcome, "checks": checks})
		if outcome == "passed" {
			r.envelope = &env
		}
		repair := outcome == "failed" && st.Repair.Mode == "repair" && st.Repair.Safety == "idempotent" && step.Attempt < st.Repair.Max
		if !repair {
			r.finish(status)
		}
		h.mu.Unlock()
		if !repair {
			return
		}
	}
}

type output []byte

func (b *output) Write(p []byte) (int, error) {
	*b = append(*b, p[:min(len(p), 65536-len(*b))]...)
	return len(p), nil
}

func verify(ctx context.Context, step Step, command string) (object, bool) {
	cmd := exec.CommandContext(ctx, "bash", "-c", strings.TrimSpace(command))
	cmd.Dir = step.Checkout
	cmd.Env = append(cmd.Environ(), "STAGEFLOW_RUN_WORKSPACE="+step.Workspace, "STAGEFLOW_STAGE_ARTIFACTS_DIR="+step.ArtifactDir)
	if id := step.Request.Task.GitIdentity; id != nil {
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME="+id.Name, "GIT_AUTHOR_EMAIL="+id.Email,
			"GIT_COMMITTER_NAME="+id.Name, "GIT_COMMITTER_EMAIL="+id.Email)
	}
	var stdout, stderr output
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return object{
		"kind": "command", "command": command, "cwd": step.Checkout,
		"stdout": string(stdout), "stderr": string(stderr), "exit_code": cmd.ProcessState.ExitCode(),
	}, err == nil
}
