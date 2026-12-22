package stageflow

import (
	"encoding/json"
	"strings"
)

type StartRequest struct {
	ProjectRoot string         `json:"project_root"`
	Pipeline    map[string]any `json:"pipeline"`
	Checkout    string         `json:"checkout"`
	GitSHA      string         `json:"git_sha"`
	Task        Task           `json:"task"`
}

type GitIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type Task struct {
	ID          string         `json:"id"`
	Goal        string         `json:"goal"`
	GitIdentity *GitIdentity   `json:"git_identity,omitempty" yaml:"git_identity,omitempty"`
	Input       map[string]any `json:"input,omitempty" yaml:"input,omitempty"`
}

type StartResult struct {
	RunID         string `json:"runId"`
	Queued        bool   `json:"queued"`
	QueuePosition int    `json:"queuePosition"`
}

type WaitResult struct {
	Reason    string `json:"reason"`
	ElapsedMS int    `json:"elapsed_ms"`
	Until     string `json:"until"`
	Run       Run    `json:"run"`
}

type Run struct {
	ID              string   `json:"run_id"`
	Status          string   `json:"status"`
	TaskID          string   `json:"task_id"`
	ProjectRoot     string   `json:"project_root"`
	Stages          []Stage  `json:"stages"`
	WaitingStageID  string   `json:"waiting_stage_id"`
	WaitingKind     string   `json:"waiting_kind"`
	WaitingPromptID string   `json:"waiting_prompt_id"`
	Manifest        Manifest `json:"run_manifest"`
}

type Stage struct {
	ID       string    `json:"stage_id"`
	Status   string    `json:"status"`
	Envelope *Envelope `json:"envelope"`

	// CostUSD is the Host's estimated total across reported attempts, not a bill.
	CostUSD *float64 `json:"cost_usd,omitempty"`
	Usage   *Usage   `json:"usage,omitempty"`
}

func (s *Stage) UnmarshalJSON(data []byte) error {
	type stage Stage
	var wire struct {
		stage
		Cost  json.RawMessage `json:"cost_usd"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*s = Stage(wire.stage)
	// Optional telemetry must never invalidate a delivery result.
	s.Usage = decodeUsage(wire.Usage)
	var cost float64
	if readNonnegative(wire.Cost, &cost) {
		s.CostUSD = &cost
	}
	return nil
}

type Envelope struct {
	Status    string         `json:"status"`
	Summary   string         `json:"summary"`
	Artifacts []string       `json:"artifacts"`
	Payload   map[string]any `json:"payload,omitempty"`
}

type Manifest struct {
	PipelineBody         map[string]any
	TaskBody, TaskSHA256 string
}

type Verification struct {
	Attempts []Attempt `json:"attempts"`
}

type Attempt struct {
	Attempt int     `json:"attempt"`
	Status  string  `json:"status"`
	Outcome string  `json:"verification_outcome"`
	Checks  []Check `json:"checks"`
}

type Check struct {
	ID, Status     string
	Stdout, Stderr string
	ExitCode       int
}

func (m *Manifest) UnmarshalJSON(data []byte) error {
	var wire struct {
		Pipeline struct{ Body map[string]any }
		Task     struct {
			Body   string
			SHA256 string `json:"bytes_sha256"`
		}
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*m = Manifest{wire.Pipeline.Body, wire.Task.Body, wire.Task.SHA256}
	return nil
}

func (c *Check) UnmarshalJSON(data []byte) error {
	var wire struct {
		ID       string `json:"check_id"`
		Status   string
		Evidence struct {
			Stdout, Stderr string
			ExitCode       int `json:"exit_code"`
		}
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*c = Check{wire.ID, wire.Status, wire.Evidence.Stdout, wire.Evidence.Stderr, wire.Evidence.ExitCode}
	return nil
}

// Latest relies on the Host returning attempts in ascending order.
func (v Verification) Latest() (Attempt, bool) {
	if len(v.Attempts) == 0 {
		return Attempt{}, false
	}
	return v.Attempts[len(v.Attempts)-1], true
}

func (a Attempt) PassedStdout(id string) (string, bool) {
	for _, check := range a.Checks {
		if check.ID == id && check.Status == "passed" {
			return strings.TrimSpace(check.Stdout), true
		}
	}
	return "", false
}
