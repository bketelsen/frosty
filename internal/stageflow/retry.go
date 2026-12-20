package stageflow

import (
	"context"
	"errors"
	"time"
)

func CapacityError(err error) bool {
	var rejected *Rejection
	return errors.As(err, &rejected) && (rejected.Code == "busy_capacity" || rejected.Code == "busy_caller_quota")
}

var ErrUnavailable = errors.New("cannot reach Stageflow after 10 minutes")

// The retry window starts on failure. Healthy long polls can last for hours.
func Retry[T any](ctx context.Context, call func() (T, error)) (T, error) {
	var zero T
	var deadline time.Time
	delay, capacityDelay := time.Second, 5*time.Second
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		v, err := call()
		if err == nil {
			return v, nil
		}
		if errors.Is(err, ErrInvalidRequest) {
			return zero, err
		}
		var interrupted *ErrInterrupted
		var rejected *Rejection
		if errors.As(err, &interrupted) {
			return zero, errors.New("the run was interrupted when Stageflow restarted")
		}
		if CapacityError(err) {
			deadline, delay = time.Time{}, time.Second
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(capacityDelay):
			}
			capacityDelay = min(time.Minute, capacityDelay*2)
			continue
		}
		if errors.As(err, &rejected) && (rejected.Code == "busy_checkout" || rejected.Status < 500 && rejected.Status != 429) {
			return zero, errors.New("the request was rejected by Stageflow")
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(10 * time.Minute)
		}
		left := time.Until(deadline)
		if left <= 0 {
			return zero, ErrUnavailable
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(min(left, delay)):
		}
		delay = min(30*time.Second, delay*2)
		if !time.Now().Before(deadline) {
			return zero, ErrUnavailable
		}
	}
}
