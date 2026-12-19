package stageflow

import (
	"errors"
	"fmt"
)

// Rejection is a structured tool error. For start_run it confirms no run began.
type Rejection struct {
	Message string `json:"error"`
	Code    string `json:"code,omitempty"`
	Status  int    `json:"status"`
}

func (r *Rejection) Error() string { return "stageflow: " + r.Message }

// ErrInvalidRequest identifies a plain-text SDK tool rejection.
var ErrInvalidRequest = errors.New("stageflow: invalid request")

// ErrUncertain requires a lookup by task ID before attempting another start.
var ErrUncertain = errors.New("stageflow: start outcome uncertain")

// ErrInterrupted identifies a stage that stopped while its run remains active.
type ErrInterrupted struct {
	RunID, StageID string
}

func (e *ErrInterrupted) Error() string {
	return fmt.Sprintf("stageflow: run %s stage %s interrupted", e.RunID, e.StageID)
}
