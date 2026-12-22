package stageflow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	sf "github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
)

const modelRow = `{"model":"org/M_1.2:+-","input_tokens":10,"output_tokens":3,"cache_read_tokens":2,"cache_write_tokens":1,"cost_usd":0.125,"unknown":"ignored"}`
const usageWire = `{"attempt_count":3,"reported_attempts":2,"models":[` + modelRow + `],"unknown":"ignored"}`

func TestReportedStageUsage(t *testing.T) {
	c, h, req := setup(t, nil)
	id := start(t, c, req)
	second := strings.Repeat("a", 128)
	want := &sf.Usage{AttemptCount: 3, ReportedAttempts: 2, Models: []sf.ModelUsage{
		{Model: "org/M_1.2:+-", InputTokens: 10, OutputTokens: 3, CacheReadTokens: 2, CacheWriteTokens: 1, CostUSD: 0.125},
		{Model: second},
	}}
	h.SetStageUsage(id, json.RawMessage(strings.Replace(usageWire, `]`, `,{"model":"`+second+`","input_tokens":0,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0}]`, 1)))
	for _, cost := range []any{nil, "bad", 0.125} {
		h.SetStageCost(id, cost)
		wait, err := c.WaitRun(t.Context(), id, "terminal")
		if err != nil {
			t.Fatal(err)
		}
		run, err := c.GetRun(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for tool, got := range map[string]sf.Run{"wait_run": wait.Run, "get_run": run} {
			if len(got.Stages) != 1 || !reflect.DeepEqual(got.Stages[0].Usage, want) {
				t.Fatalf("%s: unexpected stages %+v", tool, got.Stages)
			}
			out, err := json.Marshal(got.Stages[0])
			if err != nil || strings.Contains(string(out), "unknown") {
				t.Fatalf("%s: %s, %v", tool, out, err)
			}
		}
	}
}

// The deployment guide's bare hex bearer matches no generic credential format,
// so only the client can recognize it in a model name.
func TestStageUsageRejectsClientBearer(t *testing.T) {
	bearer := strings.Repeat("0123456789abcdef", 4) // Synthetic, 32 bytes in hex.
	root := t.TempDir()
	url, h := fakehost.New(t, root, nil)
	h.RequireBearer(bearer)
	c := sf.New(url, bearer, nil, nil)
	t.Cleanup(c.Close)
	id := start(t, c, sf.StartRequest{ProjectRoot: root, Checkout: ".", GitSHA: strings.Repeat("a", 40),
		Pipeline: map[string]any{"id": "test", "stages": []any{map[string]any{"id": "implement", "entry": true}}},
		Task:     sf.Task{ID: "frosty-1-implement-1", Goal: "write hello"}})
	if _, err := c.WaitRun(t.Context(), id, "terminal"); err != nil {
		t.Fatal(err)
	}
	h.SetStageCost(id, 0.125)
	for name, tc := range map[string]struct {
		model string
		kept  bool
	}{
		"other hex": {strings.Repeat("fedcba9876543210", 4), true},
		"exact":     {bearer, false},
		"embedded":  {"org/" + bearer + ":v1", false},
	} {
		t.Run(name, func(t *testing.T) {
			// A valid first row must not survive as a partial breakdown.
			row := strings.Replace(modelRow, "org/M_1.2:+-", tc.model, 1)
			h.SetStageUsage(id, json.RawMessage(strings.Replace(usageWire, modelRow, modelRow+","+row, 1)))
			wait, waitErr := c.WaitRun(t.Context(), id, "terminal")
			run, getErr := c.GetRun(t.Context(), id)
			if waitErr != nil || getErr != nil {
				t.Fatal(waitErr, getErr)
			}
			for tool, got := range map[string]sf.Run{"wait_run": wait.Run, "get_run": run} {
				if got.Status != "succeeded" || len(got.Stages) != 1 {
					t.Fatalf("%s: lost the run result", tool)
				}
				s := got.Stages[0]
				if s.CostUSD == nil || *s.CostUSD != 0.125 {
					t.Errorf("%s: lost the independent stage cost", tool)
				}
				if (s.Usage != nil) != tc.kept {
					t.Errorf("%s: breakdown kept = %v, want %v", tool, s.Usage != nil, tc.kept)
				}
				out, err := json.Marshal(got)
				if err != nil || strings.Contains(string(out), bearer) {
					t.Errorf("%s: decoded run contains the bearer (marshal error: %v)", tool, err)
				}
			}
		})
	}
}

func TestInvalidStageUsageDoesNotLoseResult(t *testing.T) {
	reject := func(raw string) {
		t.Helper()
		var s sf.Stage
		if err := json.Unmarshal([]byte(`{"status":"succeeded","cost_usd":1,"usage":`+raw+`}`), &s); err != nil {
			t.Fatal(err)
		}
		if s.Status != "succeeded" || s.CostUSD == nil || *s.CostUSD != 1 || s.Usage != nil {
			t.Errorf("usage %s: got %+v", raw, s)
		}
	}
	for _, raw := range []string{`null`, `false`, `1`, `[]`, `"bad"`, `{}`} {
		reject(raw)
	}
	for _, name := range []string{"", "__proto__", "prototype", "constructor", "a b", "a@b", "é", strings.Repeat("a", 129), "sk-" + strings.Repeat("x", 20)} {
		reject(strings.Replace(usageWire, "org/M_1.2:+-", name, 1))
	}
	for _, rows := range []string{"", `null`, modelRow + `,` + modelRow, modelRow + `,{}`} {
		reject(strings.Replace(usageWire, modelRow, rows, 1))
	}
	for _, n := range []string{"0", "4"} {
		reject(strings.Replace(usageWire, `"reported_attempts":2`, `"reported_attempts":`+n, 1))
	}
	for _, field := range []string{`"attempt_count":3`, `"reported_attempts":2`, `"models":[` + modelRow + `]`, `"model":"org/M_1.2:+-"`, `"input_tokens":10`, `"output_tokens":3`, `"cache_read_tokens":2`, `"cache_write_tokens":1`, `"cost_usd":0.125`} {
		key, _, _ := strings.Cut(field, ":")
		reject(strings.Replace(usageWire, field+",", "", 1))
		for _, bad := range []string{`null`, `true`, `"1 "`, `-1`, `1e999`, `-1e-999`, `0.5`} {
			if key == `"cost_usd"` && bad == "0.5" {
				continue
			}
			reject(strings.Replace(usageWire, field, key+":"+bad, 1))
		}
	}
}

func TestMalformedCostUnderflow(t *testing.T) {
	var stage sf.Stage
	if err := json.Unmarshal([]byte(`{"cost_usd":-1e-999}`), &stage); err != nil || stage.CostUSD != nil {
		t.Fatal(stage, err)
	}
}
