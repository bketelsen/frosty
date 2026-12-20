package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
)

func TestPublicationRechecksEveryCorrectionRound(t *testing.T) {
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.RunID == "run-2" {
			env.Payload["verdict"] = "changes_requested"
		}
		return env
	})
	task := f.run(t, "reviewed")
	ctx := t.Context()
	plan, err := StoredPlan(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := f.Store.Steps(ctx, task.ID)
	if err != nil || len(steps) != 6 {
		t.Fatal(len(steps), err)
	}
	check := func(want bool) {
		t.Helper()
		checkout, err := PublicationEvidence(ctx, f.SF, task, plan, steps)
		if (err == nil) != want || want && checkout != steps[5].Checkout {
			t.Fatalf("want valid=%v, got %q, %v", want, checkout, err)
		}
	}
	check(true)
	original := steps[0].Outcome
	steps[0].Outcome = strings.Replace(original, "snow[bot]", "other[bot]", 1)
	check(false)
	steps[0].Outcome = original
	// A pre-migration approval is valid only while the full run can be verified.
	for i, s := range steps {
		if s.Name == "acceptance" {
			continue
		}
		var v proof.Receipt
		if err = json.Unmarshal([]byte(s.Outcome), &v); err != nil {
			t.Fatal(err)
		}
		legacy := proof.Receipt{GitIdentity: v.GitIdentity, Attempt: v.Attempt, Candidate: v.Candidate, Summary: v.Summary, Verdict: v.Verdict, PRSummary: v.PRSummary, Acceptance: v.Acceptance}
		b, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		steps[i].Outcome = string(b)
	}
	check(true)
	url, _ := fakehost.New(t, t.TempDir(), nil)
	missing := stageflow.New(url, "", nil, nil)
	defer missing.Close()
	if _, err := PublicationEvidence(ctx, missing, task, plan, steps); err == nil {
		t.Fatal("accepted a legacy receipt with no proof")
	}
	steps[0].Attempts++
	check(false)
	steps[0].Attempts--
	steps[2].Outcome = steps[5].Outcome
	check(false)
}

func TestPublicationRetriesEvidenceReads(t *testing.T) {
	f := newFixture(t, 4, successful)
	task := f.run(t, "reviewed")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	plan, err := StoredPlan(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := f.Store.Steps(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"get_run", "get_stage"} {
		t.Run(tool, func(t *testing.T) {
			var calls atomic.Int32
			client := stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
				if r.Body != nil {
					body, err := io.ReadAll(r.Body)
					r.Body.Close()
					if err != nil {
						return nil, err
					}
					r.Body = io.NopCloser(bytes.NewReader(body))
					var msg struct{ Params struct{ Name string } }
					if json.Unmarshal(body, &msg) == nil && msg.Params.Name == tool && calls.Add(1) == 1 {
						if tool == "get_run" {
							return nil, errors.New("transport failure")
						}
						f.host.PlainErrorNext(`{"error":"busy","status":503}`)
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			})}, nil)
			defer client.Close()
			start := time.Now()
			if _, err := PublicationEvidence(ctx, client, task, plan, steps); err != nil || calls.Load() != 3 || time.Since(start) < time.Second {
				t.Fatalf("expected backoff and retry, got %d calls, %v", calls.Load(), err)
			}
		})
	}
}
