package agentapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCapacityConfiguredAlwaysEmitsCollections(t *testing.T) {
	n := 0
	c := Capacity{Schema: 1, SchedulerConfigured: true, Limits: &CapacityLimits{}, Occupied: &n, Free: &n}
	b, _ := json.Marshal(c)
	for _, k := range []string{`"tasks":{}`, `"reviews":{}`, `"repos":[]`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s missing %s", b, k)
		}
	}
	b, _ = json.Marshal(Capacity{Schema: 1})
	if strings.Contains(string(b), "tasks") || strings.Contains(string(b), "limits") || !strings.Contains(string(b), `"scheduler_configured":false`) {
		t.Fatal(string(b))
	}
}
