package mcpserver

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/store"
)

func TestBridgeUsageTool(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	b, err := st.CreateBatch(t.Context(), "fp", []store.Task{{Repo: "sentinel-owner/sentinel-repo", Name: "sentinel-task", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := st.Batch(t.Context(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := `{"stage_id":"implement","cost_usd":0.5,"breakdown":{"attempt_count":1,"reported_attempts":1,"models":[{"model":"sentinel/claude-model","input_tokens":5,"output_tokens":6,"cache_read_tokens":7,"cache_write_tokens":8,"cost_usd":0.25}]}}`
	if _, err := st.SaveStep(t.Context(), store.Step{TaskID: tasks[0].ID, Name: "implement", Round: 1, RunID: "sentinel-run-id", Status: "error", Outcome: "sentinel-error", StartedAt: time.Now().Add(-time.Hour), Usage: json.RawMessage(receipt)}); err != nil {
		t.Fatal(err)
	}
	before, _ := st.RecentEvents(t.Context(), 100)
	cs := connectTo(t, New(agentapi.New(st, reader{}, nil, "test", nil), "test", nil))
	got := call(t, cs, "bridge_usage", nil, false)
	var u map[string]any
	if err := json.Unmarshal([]byte(got), &u); err != nil || u["schema"] != float64(1) || u["starts"] != float64(1) || u["breakdown_runs"] != float64(1) {
		t.Fatal(got, err)
	}
	if !strings.Contains(got, `"claude":{"input_tokens":5`) || !strings.Contains(got, `"gpt":null`) || len(got) > 2000 {
		t.Fatal(got)
	}
	for _, leak := range []string{"sentinel", "run_id", "task"} {
		if strings.Contains(got, leak) {
			t.Fatalf("%s leaked: %s", leak, got)
		}
	}
	if call(t, cs, "bridge_usage", map[string]any{"extra": 1}, true) == "" {
		t.Fatal("extra argument accepted")
	}
	after, _ := st.RecentEvents(t.Context(), 100)
	if len(after) != len(before) {
		t.Fatal("tool wrote an event")
	}
	st.Close()
	if msg := call(t, cs, "bridge_usage", nil, true); strings.Contains(msg, "sqlite") || strings.Contains(msg, "closed") {
		t.Fatal(msg)
	}
}
