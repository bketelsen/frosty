package delivery

import "context"

// Schedule runs one scheduling pass, as Loop does on each wake-up.
func (s *Scheduler) Schedule(ctx context.Context, launch func(int64, bool)) error {
	return s.schedule(ctx, launch)
}
