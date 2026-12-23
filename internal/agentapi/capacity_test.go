package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/store"
)

func observing(o delivery.CapacityObservation, err error) func(context.Context) (delivery.CapacityObservation, error) {
	return func(context.Context) (delivery.CapacityObservation, error) { return o, err }
}

func TestCapacityFreeIsClampedAndCappedByGlobal(t *testing.T) {
	a, _ := setup(t)
	a.WithCapacity(observing(delivery.CapacityObservation{MaxTasks: 4, MaxTasksPerRepo: 2, Capacity: store.Capacity{
		Occupied: 3, Tasks: map[string]int{"queued": 2}, Reviews: map[string]int{"running": 1},
		Repos: []store.RepoCapacity{{Repo: "a/a", Occupied: 0}, {Repo: "b/b", Occupied: 2}, {Repo: "c/c", Occupied: 1}},
	}}, nil))
	c, err := a.Capacity(t.Context())
	if err != nil || !c.SchedulerConfigured || *c.Occupied != 3 || *c.Free != 1 {
		t.Fatal(c, err)
	}
	want := []RepoSlots{{"a/a", 0, 1}, {"b/b", 2, 0}, {"c/c", 1, 1}}
	for i, r := range c.Repos {
		if r != want[i] {
			t.Fatal(c.Repos)
		}
	}
}

func TestCapacityLimitBelowOccupancyKeepsOccupiedUnclamped(t *testing.T) {
	a, _ := setup(t)
	a.WithCapacity(observing(delivery.CapacityObservation{MaxTasks: 1, MaxTasksPerRepo: 1, Capacity: store.Capacity{
		Occupied: 5, Repos: []store.RepoCapacity{{Repo: "a/a", Occupied: 5}},
	}}, nil))
	c, err := a.Capacity(t.Context())
	if err != nil || *c.Occupied != 5 || *c.Free != 0 || c.Repos[0].Occupied != 5 || c.Repos[0].Free != 0 {
		t.Fatal(c, err)
	}
}

func TestCapacityWithoutSchedulerFabricatesNothing(t *testing.T) {
	a, _ := setup(t)
	c, err := a.Capacity(t.Context())
	if err != nil || c.SchedulerConfigured {
		t.Fatal(c, err)
	}
	data, _ := json.Marshal(c)
	for _, k := range []string{"limits", "occupied", "free", "tasks", "reviews", "repos"} {
		if strings.Contains(string(data), `"`+k+`"`) {
			t.Fatal(string(data))
		}
	}
}

func TestCapacityFailsClosed(t *testing.T) {
	a, _ := setup(t)
	a.WithCapacity(observing(delivery.CapacityObservation{}, errors.New("database is locked: /srv/secret/path")))
	if _, err := a.Capacity(t.Context()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	var repos []store.RepoCapacity
	for i := range maxCapacityRepos + 1 {
		repos = append(repos, store.RepoCapacity{Repo: strings.Repeat("r", 5) + string(rune('a'+i%26)) + "/x"})
	}
	a.WithCapacity(observing(delivery.CapacityObservation{MaxTasks: 4, MaxTasksPerRepo: 2, Capacity: store.Capacity{Repos: repos}}, nil))
	if _, err := a.Capacity(t.Context()); err == nil {
		t.Fatal("too many repos")
	}
	big := map[string]int{}
	for i := range 2000 {
		big[strings.Repeat("s", 30)+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676))] = i
	}
	a.WithCapacity(observing(delivery.CapacityObservation{MaxTasks: 4, MaxTasksPerRepo: 2, Capacity: store.Capacity{Tasks: big}}, nil))
	if _, err := a.Capacity(t.Context()); err == nil {
		t.Fatal("oversize")
	}
}
