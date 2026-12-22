package stageflow_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	sf "github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
)

func setup(t *testing.T, script fakehost.Script) (*sf.Client, *fakehost.Host, sf.StartRequest) {
	t.Helper()
	root := t.TempDir()
	url, h := fakehost.New(t, root, script)
	h.RequireBearer("fixture-token")
	t.Setenv("CREDENTIALS_DIRECTORY", t.TempDir())
	if err := os.WriteFile(filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "drive"), []byte("fixture-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := sf.NewFromConfig(config.Stageflow{MCPURL: url, TokenFile: "drive"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	dir := ".frosty/1/implement-1"
	if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
		t.Fatal(err)
	}
	return c, h, sf.StartRequest{ProjectRoot: root, Checkout: dir, GitSHA: strings.Repeat("a", 40),
		Pipeline: map[string]any{"id": "test", "stages": []any{map[string]any{"id": "implement", "entry": true}}},
		Task:     sf.Task{ID: "frosty-1-implement-1", Goal: "write hello", Input: map[string]any{"name": "hello"}}}
}

func start(t *testing.T, c *sf.Client, r sf.StartRequest) string {
	t.Helper()
	out, err := c.StartRun(t.Context(), r)
	if err != nil || out.RunID == "" {
		t.Fatalf("start = %+v, %v", out, err)
	}
	return out.RunID
}

func TestStartRunSendsBearerAndInlinePipeline(t *testing.T) {
	c, h, r := setup(t, nil)
	id := start(t, c, r)
	if got := h.Starts(); len(got) != 1 || !reflect.DeepEqual(got[0], r) {
		t.Fatalf("starts = %+v", got)
	}
	run, err := c.GetRun(t.Context(), id)
	if err != nil || run.ID != id || run.TaskID != r.Task.ID || run.ProjectRoot != r.ProjectRoot ||
		!reflect.DeepEqual(run.Manifest.PipelineBody, r.Pipeline) ||
		!strings.Contains(run.Manifest.TaskBody, "name: hello") || len(run.Manifest.TaskSHA256) != 64 {
		t.Fatalf("run = %+v, %v", run, err)
	}
}

func TestStartRunRejectionIsTyped(t *testing.T) {
	c, h, r := setup(t, nil)
	h.RejectNext(sf.Rejection{Message: "busy", Code: "busy_checkout", Status: 409})
	_, err := c.StartRun(t.Context(), r)
	var rejection *sf.Rejection
	if !errors.As(err, &rejection) || rejection.Message != "busy" || rejection.Status != 409 || rejection.Code != "busy_checkout" || errors.Is(err, sf.ErrUncertain) || len(h.Starts()) != 0 {
		t.Fatalf("rejection = %v", err)
	}
	h.RejectNext(sf.Rejection{Message: "fixture-token", Code: "fixture-token"})
	_, err = c.StartRun(t.Context(), r)
	if !errors.As(err, &rejection) || strings.Contains(err.Error()+rejection.Code, "fixture-token") {
		t.Fatal("rejection was not sanitized")
	}
}

func TestStartRunUnstructuredErrorIsUncertain(t *testing.T) {
	c, h, r := setup(t, nil)
	h.LoseNextStartReply()
	_, err := c.StartRun(t.Context(), r)
	if !errors.Is(err, sf.ErrUncertain) || errors.Is(err, sf.ErrInvalidRequest) {
		t.Fatalf("start error = %v", err)
	}
	if ids := h.DeletedSessions(); len(ids) != 1 || ids[0] == "" {
		t.Errorf("lost start reply DELETEs = %v", ids)
	}
	if id, ok, err := c.FindRunByTaskID(t.Context(), r.Task.ID, time.Time{}); err != nil || !ok || id == "" || len(h.Starts()) != 1 {
		t.Fatalf("lookup = %q, %v, %v", id, ok, err)
	}
}

func TestWaitRunLoopsOnTimeout(t *testing.T) {
	c, h, r := setup(t, nil)
	h.TimeoutNextWait()
	id := start(t, c, r)
	w, err := c.WaitRun(t.Context(), id, "terminal")
	if err != nil || w.Run.Status != "succeeded" || w.Run.ID != id || w.Reason == "timeout" || h.WaitCount() != 2 {
		t.Fatalf("wait = %+v, %v, calls %d", w, err, h.WaitCount())
	}
}

func TestClientReinitializesAfterSessionLoss(t *testing.T) {
	c, h, r := setup(t, nil)
	id := start(t, c, r)
	if _, err := c.WaitRun(t.Context(), id, "terminal"); err != nil {
		t.Fatal(err)
	}
	h.Restart()
	w, err := c.WaitRun(t.Context(), id, "terminal")
	if err != nil || w.Run.ID != id || h.Initializations() != 2 || len(h.Starts()) != 1 {
		t.Fatalf("after restart = %+v, %v, initializations %d", w, err, h.Initializations())
	}
}

func TestFindRunByTaskID(t *testing.T) {
	c, _, r := setup(t, nil)
	since := time.Now().Add(-time.Minute)
	id := start(t, c, r)
	if _, ok, err := c.FindRunByTaskID(t.Context(), r.Task.ID, since, "another-pipeline"); err != nil || ok {
		t.Fatal("pipeline filter ignored", err)
	}
	for _, tc := range []struct {
		task  string
		since time.Time
		want  string
	}{{r.Task.ID, since, id}, {"other", since, ""}, {r.Task.ID, time.Now().Add(time.Hour), ""}} {
		got, ok, err := c.FindRunByTaskID(t.Context(), tc.task, tc.since)
		if err != nil || ok != (tc.want != "") || got != tc.want {
			t.Errorf("lookup = %q, %v, %v", got, ok, err)
		}
	}
}

func TestVerificationLatestAndPassedStdout(t *testing.T) {
	if _, ok := (sf.Verification{}).Latest(); ok {
		t.Fatal("empty verification has a latest attempt")
	}
	c, _, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
		if s.Attempt == 2 {
			if err := os.WriteFile(filepath.Join(s.Checkout, "hello"), []byte(" hi \n"), 0600); err != nil {
				t.Error(err)
			}
		}
		return sf.Envelope{Status: "success", Summary: "done", Payload: map[string]any{"result": "ok"}}
	})
	stage := r.Pipeline["stages"].([]any)[0].(map[string]any)
	stage["verify"] = []any{map[string]any{"id": "read", "type": "command", "run": "cat hello"}, map[string]any{"id": "last", "type": "command", "run": "echo ran"}}
	stage["on_verify_fail"] = map[string]any{"mode": "repair", "retry_safety": "idempotent", "max_attempts": 2}
	id := start(t, c, r)
	if _, err := c.WaitRun(t.Context(), id, "terminal"); err != nil {
		t.Fatal(err)
	}
	v, err := c.Verification(t.Context(), id, "implement")
	a, ok := v.Latest()
	if err != nil || !ok || len(v.Attempts) != 2 || a.Attempt != 2 || a.Outcome != "passed" ||
		v.Attempts[0].Outcome != "failed" || len(v.Attempts[0].Checks) != 2 ||
		v.Attempts[0].Checks[0].ExitCode == 0 || v.Attempts[0].Checks[0].Stderr == "" {
		t.Fatalf("verification = %+v, %v", v, err)
	}
	if _, ok := v.Attempts[0].PassedStdout("read"); ok {
		t.Error("failed check passed")
	}
	if got, ok := a.PassedStdout("read"); !ok || got != "hi" {
		t.Errorf("stdout = %q, %v", got, ok)
	}
	if _, err := c.Envelope(t.Context(), id, "implement", 1); err == nil {
		t.Error("stored envelope on failed verification")
	}
	if e, err := c.Envelope(t.Context(), id, "implement", 2); err != nil || e.Payload["result"] != "ok" {
		t.Fatalf("envelope = %+v, %v", e, err)
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	entered := make(chan struct{})
	c, h, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
		close(entered)
		<-ctx.Done()
		return sf.Envelope{}
	})
	id := start(t, c, r)
	<-entered
	done := make(chan error, 1)
	go func() {
		w, err := c.WaitRun(t.Context(), id, "terminal")
		if err == nil && w.Run.Status != "cancelled" {
			err = errors.New("run was not cancelled")
		}
		done <- err
	}()
	if err := c.CancelRun(t.Context(), id, "withdrawn"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || h.CancelReason(id) != "withdrawn" {
		t.Fatalf("cancel: %v", err)
	}
}

func TestArtifactTextOnly(t *testing.T) {
	c, _, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
		for name, content := range map[string]string{"pr-summary.md": "summary", "binary": "\xff"} {
			if err := os.WriteFile(filepath.Join(s.ArtifactDir, name), []byte(content), 0600); err != nil {
				t.Error(err)
			}
		}
		return sf.Envelope{Status: "success"}
	})
	id := start(t, c, r)
	if _, err := c.WaitRun(t.Context(), id, "terminal"); err != nil {
		t.Fatal(err)
	}
	const prefix = "stages/implement/attempts/1/artifacts/"
	if got, err := c.Artifact(t.Context(), id, prefix+"pr-summary.md"); err != nil || got != "summary" {
		t.Fatalf("artifact = %q, %v", got, err)
	}
	if _, err := c.Artifact(t.Context(), id, prefix+"binary"); err == nil {
		t.Fatal("accepted non-UTF-8")
	}
}

func TestRestartInterruptsActiveWait(t *testing.T) {
	release := make(chan struct{})
	c, h, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return sf.Envelope{Status: "success"}
	})
	id := start(t, c, r)
	wait := make(chan error, 1)
	go func() { _, err := c.WaitRun(t.Context(), id, "terminal"); wait <- err }()
	deadline := time.Now().Add(2 * time.Second)
	for h.WaitCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("wait never started")
		}
		time.Sleep(time.Millisecond)
	}
	restarted := make(chan struct{})
	go func() { h.Restart(); close(restarted) }()
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("restart blocked on active wait")
	}
	close(release)
	select {
	case err := <-wait:
		requireInterrupted(t, err, id)
	case <-time.After(2 * time.Second):
		t.Fatal("wait never returned")
	}
	if !h.Resume(id) {
		t.Fatal("could not resume interrupted run")
	}
	w, err := c.WaitRun(t.Context(), id, "terminal")
	if err != nil || w.Run.Status != "succeeded" || len(h.Starts()) != 1 {
		t.Fatalf("resume: %+v, %v", w, err)
	}
}

func TestRepairStopsAtMaxAttempts(t *testing.T) {
	c, _, r := setup(t, nil)
	stage := r.Pipeline["stages"].([]any)[0].(map[string]any)
	stage["verify"] = []any{map[string]any{"id": "fail", "type": "command", "run": "exit 42"}}
	stage["on_verify_fail"] = map[string]any{"mode": "repair", "retry_safety": "idempotent", "max_attempts": 3}
	id := start(t, c, r)
	w, err := c.WaitRun(t.Context(), id, "terminal")
	if err != nil || w.Run.Status != "failed" || w.Run.Stages[0].Envelope != nil {
		t.Fatalf("run = %+v, %v", w, err)
	}
	v, err := c.Verification(t.Context(), id, "implement")
	if err != nil || len(v.Attempts) != 3 {
		t.Fatalf("attempts = %+v, %v", v, err)
	}
}

func TestCancelFinishedRunRejected(t *testing.T) {
	for _, status := range []string{"succeeded", "failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			c, h, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
				switch status {
				case "failed":
					return sf.Envelope{Status: "failure"}
				case "cancelled":
					<-ctx.Done()
				}
				return sf.Envelope{Status: "success"}
			})
			id := start(t, c, r)
			if status == "cancelled" {
				if err := c.CancelRun(t.Context(), id, "first"); err != nil {
					t.Fatal(err)
				}
			}
			w, err := c.WaitRun(t.Context(), id, "terminal")
			if err != nil || w.Run.Status != status {
				t.Fatalf("wait = %+v, %v", w, err)
			}
			err = c.CancelRun(t.Context(), id, "late")
			var rejection *sf.Rejection
			if !errors.As(err, &rejection) || rejection.Status != 409 || rejection.Message != "Run is "+status+" and cannot be cancelled" || rejection.Code != "" || h.CancelReason(id) == "late" {
				t.Fatalf("late cancellation = %+v", err)
			}
		})
	}
}

func TestStageOutputSchema(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    string
	}{
		{"absent", nil, "failed"},
		{"missing required", map[string]any{"summary": "done"}, "failed"},
		{"outside enum", map[string]any{"verdict": "maybe"}, "failed"},
		{"valid", map[string]any{"verdict": "approve"}, "succeeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
				return sf.Envelope{Status: "success", Payload: tc.payload}
			})
			stage := r.Pipeline["stages"].([]any)[0].(map[string]any)
			stage["io"] = map[string]any{"output": map[string]any{"schema": map[string]any{
				"type": "object", "required": []string{"verdict"},
				"properties": map[string]any{"verdict": map[string]any{"enum": []string{"approve", "changes_requested"}}},
			}}}
			stage["verify"] = []any{map[string]any{"id": "run", "type": "command", "run": "true"}}
			id := start(t, c, r)
			w, err := c.WaitRun(t.Context(), id, "terminal")
			if err != nil || w.Run.Status != tc.want {
				t.Fatalf("wait = %+v, %v", w, err)
			}
			v, err := c.Verification(t.Context(), id, "implement")
			a, ok := v.Latest()
			if err != nil || !ok || a.Status != tc.want {
				t.Fatalf("verification = %+v, %v", v, err)
			}
			if tc.want == "failed" && (a.Outcome != "not_run" || len(a.Checks) != 0 || w.Run.Stages[0].Envelope != nil) {
				t.Fatalf("invalid output reached verification or was stored: %+v", a)
			}
		})
	}
}

func requireInterrupted(t *testing.T, err error, id string) {
	t.Helper()
	var interrupted *sf.ErrInterrupted
	if !errors.As(err, &interrupted) || interrupted.RunID != id || interrupted.StageID != "implement" {
		t.Fatalf("expected interrupted run %s stage implement, got %v", id, err)
	}
}

func TestWaitRunReturnsInterrupted(t *testing.T) {
	entered := make(chan struct{})
	stopped := make(chan struct{})
	c, h, r := setup(t, func(ctx context.Context, s fakehost.Step) sf.Envelope {
		close(entered)
		<-ctx.Done()
		close(stopped)
		return sf.Envelope{Status: "success"}
	})
	id := start(t, c, r)
	<-entered
	h.Restart()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	w, err := c.WaitRun(ctx, id, "terminal")
	requireInterrupted(t, err, id)
	if w.Reason != "timeout" || w.Run.Status != "running" || len(w.Run.Stages) != 1 || w.Run.Stages[0].Status != "interrupted" || h.WaitCount() != 1 {
		t.Fatalf("interrupted run = %+v, waits = %d", w, h.WaitCount())
	}
	// A timeout without stage details must trigger get_run before another wait.
	h.TimeoutNextWait()
	w, err = c.WaitRun(ctx, id, "terminal")
	requireInterrupted(t, err, id)
	if w.Run.Manifest.TaskBody == "" || h.WaitCount() != 2 {
		t.Fatalf("missing get_run after sparse timeout: %+v, waits = %d", w, h.WaitCount())
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("script still running after restart")
	}
}

func TestFindRunByTaskIDWholeSecond(t *testing.T) {
	c, h, r := setup(t, nil)
	since := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	created := since.Add(123 * time.Millisecond)
	h.SetNextCreatedAt(created)
	id := start(t, c, r)
	for _, lower := range []time.Time{since, created, created.Add(999 * time.Microsecond)} {
		got, ok, err := c.FindRunByTaskID(t.Context(), r.Task.ID, lower)
		if err != nil || !ok || got != id {
			t.Errorf("since %v: got %q, %v, %v", lower, got, ok, err)
		}
	}
}

func TestPlainTextToolError(t *testing.T) {
	c, h, r := setup(t, nil)
	const msg = "Input validation error: invalid arguments"
	h.PlainErrorNext(msg)
	if _, err := c.StartRun(t.Context(), r); !errors.Is(err, sf.ErrUncertain) || !errors.Is(err, sf.ErrInvalidRequest) || !strings.Contains(err.Error(), msg) || len(h.Starts()) != 0 {
		t.Fatalf("start = %v", err)
	}
	id := start(t, c, r)
	h.PlainErrorNext(msg)
	_, err := c.GetRun(t.Context(), id)
	var rejection *sf.Rejection
	if err == nil || errors.As(err, &rejection) || errors.Is(err, sf.ErrUncertain) {
		t.Fatalf("get_run = %v", err)
	}
}

func TestClientDeletesSessions(t *testing.T) {
	c, h, r := setup(t, nil)
	id := start(t, c, r)
	if _, err := c.WaitRun(t.Context(), id, "terminal"); err != nil {
		t.Fatal(err)
	}
	h.Restart()
	if _, err := c.GetRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if ids := h.DeletedSessions(); len(ids) != 1 || ids[0] == "" {
		t.Errorf("session loss DELETEs = %v", ids)
	}
	c.Close()
	c.Close()
	if ids := h.DeletedSessions(); len(ids) != 2 || ids[1] == "" || ids[0] == ids[1] {
		t.Errorf("session DELETEs after close = %v", ids)
	}
}

func TestReportedStageCost(t *testing.T) {
	c, h, req := setup(t, nil)
	id := start(t, c, req)
	zero, estimate := 0.0, 0.0125
	for _, tc := range []struct {
		wire any
		want *float64
	}{
		{nil, nil}, {estimate, &estimate}, {0, &zero},
		{(*float64)(nil), nil}, {"0", nil}, {-1, nil}, {map[string]any{}, nil},
	} {
		h.SetStageCost(id, tc.wire)
		wait, err := c.WaitRun(t.Context(), id, "terminal")
		if err != nil {
			t.Fatal(err)
		}
		run, err := c.GetRun(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for tool, got := range map[string]sf.Run{"wait_run": wait.Run, "get_run": run} {
			if got.Status != "succeeded" || len(got.Stages) != 1 || got.Stages[0].Envelope == nil ||
				!reflect.DeepEqual(got.Stages[0].CostUSD, tc.want) {
				t.Errorf("%s cost_usd=%#v: status=%s stages=%+v", tool, tc.wire, got.Status, got.Stages)
			}
		}
	}
}
