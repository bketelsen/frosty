package humanapi

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/bketelsen/frosty/internal/config"
)

// useDefault in a limits binding clears the override.
const useDefault = "default"

// keepValue in a limits binding leaves that limit as it is now, so a form that
// changed one setting cannot write back stale values for the others.
const keepValue = "keep"

var limitKeys = [...]string{"max_tasks", "max_tasks_per_repo", "budget"}

var limitsMu sync.Mutex

func limitField(l *config.Limits, key string) *int {
	switch key {
	case "max_tasks":
		return &l.MaxTasks
	case "max_tasks_per_repo":
		return &l.MaxTasksPerRepo
	}
	return &l.Budget
}

// LimitsBinding is the canonical text of the values the owner saw. Each value
// is a number or "default" (clear the override).
func LimitsBinding(maxTasks, perRepo, budget string) string {
	return fmt.Sprintf("max_tasks=%s;max_tasks_per_repo=%s;budget=%s", maxTasks, perRepo, budget)
}

// LimitRow is one limit as the settings page shows it.
type LimitRow struct {
	Key                string
	Effective, Default int
	Override           bool
}

// Limits reports the effective values, config defaults and override markers.
func (h *API) Limits(ctx context.Context) ([]LimitRow, error) {
	eff, over, err := h.st.LimitState(ctx, h.defaults)
	if err != nil {
		return nil, errStore
	}
	rows := make([]LimitRow, len(limitKeys))
	for i, k := range limitKeys {
		rows[i] = LimitRow{k, *limitField(&eff, k), *limitField(&h.defaults, k), over[k]}
	}
	return rows, nil
}

type limitChange struct {
	set     map[string]int
	clear   []string
	raises  bool
	summary string
}

func (h *API) planLimits(ctx context.Context, binding string) (limitChange, error) {
	var c limitChange
	parts := strings.Split(binding, ";")
	if len(parts) != len(limitKeys) {
		return c, refusal("invalid limits")
	}
	cur, over, err := h.st.LimitState(ctx, h.defaults)
	if err != nil {
		return c, errStore
	}
	next := cur
	c.set = map[string]int{}
	var desc []string
	for i, k := range limitKeys {
		v, ok := strings.CutPrefix(parts[i], k+"=")
		if !ok {
			return c, refusal("invalid limits")
		}
		if v == keepValue {
			desc = append(desc, k+" unchanged")
			continue
		}
		if v == useDefault {
			*limitField(&next, k) = *limitField(&h.defaults, k)
			if over[k] {
				c.clear = append(c.clear, k)
			}
			desc = append(desc, fmt.Sprintf("%s default (%d)", k, *limitField(&h.defaults, k)))
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || strconv.Itoa(n) != v {
			return c, refusal("invalid limits")
		}
		*limitField(&next, k) = n
		if n != *limitField(&cur, k) {
			c.set[k] = n
		}
		desc = append(desc, fmt.Sprintf("%s %d", k, n))
	}
	if next.MaxTasks < 1 || next.MaxTasksPerRepo < 1 || next.MaxTasksPerRepo > next.MaxTasks || next.Budget < 1 || next.Budget > 10 {
		return c, refusal("invalid limits")
	}
	for _, k := range limitKeys {
		if *limitField(&next, k) > *limitField(&cur, k) {
			c.raises = true
		}
	}
	c.summary = "Change delivery limits: " + strings.Join(desc, ", ")
	return c, nil
}

// LimitsPreview validates the binding and reports whether it needs a passkey
// and what the passkey prompt should say. It writes nothing.
func (h *API) LimitsPreview(ctx context.Context, binding string) (needsPasskey bool, summary string, err error) {
	c, err := h.planLimits(ctx, binding)
	return c.raises, c.summary, err
}

// ChangeLimits applies the bound values. A change that raises any effective
// limit needs a passkey; one that only lowers or keeps them does not.
func (h *API) ChangeLimits(ctx context.Context, binding string, by Approver) error {
	return h.audit(ctx, "change_limits", 0, binding, by, func(int64) error {
		limitsMu.Lock()
		defer limitsMu.Unlock()
		c, err := h.planLimits(ctx, binding)
		if err != nil {
			return err
		}
		if c.raises && strings.TrimSpace(by.CredentialID) == "" {
			return refusal("passkey required")
		}
		set := make(map[string]string, len(c.set))
		for k, n := range c.set {
			set[k] = strconv.Itoa(n)
		}
		if h.st.ApplySettings(ctx, set, c.clear) != nil {
			return errStore
		}
		return nil
	})
}
