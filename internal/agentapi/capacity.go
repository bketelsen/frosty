package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/bketelsen/frosty/internal/delivery"
)

// WithCapacity gives the API a narrow read callback for scheduler slots. It
// is an observation only: the callback cannot schedule, claim or stop work.
func (a *API) WithCapacity(read func(context.Context) (delivery.CapacityObservation, error)) {
	a.capacity = read
}

type CapacityLimits struct {
	MaxTasks        int `json:"max_tasks"`
	MaxTasksPerRepo int `json:"max_tasks_per_repo"`
}

type RepoSlots struct {
	Repo     string `json:"repo"`
	Occupied int    `json:"occupied"`
	Free     int    `json:"free"`
}

// Capacity is the bridge_queue result. Slots are Frosty's admission budget,
// not Stageflow Host availability: free > 0 does not promise a Host can run
// work now. Without a scheduler only schema, observed_at and
// scheduler_configured:false are present.
type Capacity struct {
	Schema              int             `json:"schema"`
	ObservedAt          string          `json:"observed_at"`
	SchedulerConfigured bool            `json:"scheduler_configured"`
	Limits              *CapacityLimits `json:"limits,omitempty"`
	Occupied            *int            `json:"occupied,omitempty"`
	Free                *int            `json:"free,omitempty"`
	Tasks               map[string]int  `json:"tasks,omitempty"`
	Reviews             map[string]int  `json:"reviews,omitempty"`
	Repos               []RepoSlots     `json:"repos,omitempty"`
}

// MarshalJSON always emits tasks, reviews and repos (as {} / [] when empty)
// when the scheduler is configured, and omits all capacity fields otherwise.
func (c Capacity) MarshalJSON() ([]byte, error) {
	if !c.SchedulerConfigured {
		return json.Marshal(struct {
			Schema              int    `json:"schema"`
			ObservedAt          string `json:"observed_at"`
			SchedulerConfigured bool   `json:"scheduler_configured"`
		}{c.Schema, c.ObservedAt, false})
	}
	return json.Marshal(struct {
		Schema              int             `json:"schema"`
		ObservedAt          string          `json:"observed_at"`
		SchedulerConfigured bool            `json:"scheduler_configured"`
		Limits              *CapacityLimits `json:"limits"`
		Occupied            *int            `json:"occupied"`
		Free                *int            `json:"free"`
		Tasks               map[string]int  `json:"tasks"`
		Reviews             map[string]int  `json:"reviews"`
		Repos               []RepoSlots     `json:"repos"`
	}{c.Schema, c.ObservedAt, true, c.Limits, c.Occupied, c.Free, nonNil(c.Tasks), nonNil(c.Reviews), nonRepos(c.Repos)})
}

func nonRepos(r []RepoSlots) []RepoSlots {
	if r == nil {
		return []RepoSlots{}
	}
	return r
}

const (
	maxCapacityBytes = 16 << 10
	maxCapacityRepos = 100
)

var errCapacityTooLarge = errors.New("queue observation is too large to report completely")

// Capacity reports scheduler slot use and delivery counts. It fails closed
// rather than return a partial or truncated result.
func (a *API) Capacity(ctx context.Context) (Capacity, error) {
	out := Capacity{Schema: 1, ObservedAt: time.Now().UTC().Format(time.RFC3339)}
	if a.capacity == nil {
		return out, nil
	}
	o, err := a.capacity(ctx)
	if err != nil {
		return Capacity{}, errors.New("queue observation is unavailable")
	}
	if len(o.Repos) > maxCapacityRepos {
		return Capacity{}, errCapacityTooLarge
	}
	globalFree := max(0, o.MaxTasks-o.Occupied)
	out.SchedulerConfigured = true
	out.Limits = &CapacityLimits{MaxTasks: o.MaxTasks, MaxTasksPerRepo: o.MaxTasksPerRepo}
	out.Occupied, out.Free = &o.Occupied, &globalFree
	out.Tasks, out.Reviews = nonNil(o.Tasks), nonNil(o.Reviews)
	out.Repos = []RepoSlots{}
	for _, r := range o.Repos {
		out.Repos = append(out.Repos, RepoSlots{Repo: r.Repo, Occupied: r.Occupied, Free: min(globalFree, max(0, o.MaxTasksPerRepo-r.Occupied))})
	}
	if data, err := json.Marshal(out); err != nil || len(data) > maxCapacityBytes {
		return Capacity{}, errCapacityTooLarge
	}
	return out, nil
}

func nonNil(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}
