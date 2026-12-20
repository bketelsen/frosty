package proof

import "github.com/bketelsen/frosty/internal/store"

// Granted counts the attempts the owner granted for a round (ADR-0020). A
// grant step becomes available at the start of its round.
func Granted(steps []store.Step, round int) int {
	n := 0
	for _, s := range steps {
		if s.Name == "grant" && s.Round == round && s.Status == "succeeded" && s.Attempts > 0 {
			n += s.Attempts
		}
	}
	return n
}

// GrantedBefore counts the attempts granted for rounds before round.
func GrantedBefore(steps []store.Step, round int) int {
	n := 0
	for r := 1; r < round; r++ {
		n += Granted(steps, r)
	}
	return n
}

// GrantedTotal counts every granted attempt in the history.
func GrantedTotal(steps []store.Step) int {
	n := 0
	for _, s := range steps {
		if s.Name == "grant" && s.Status == "succeeded" && s.Attempts > 0 {
			n += s.Attempts
		}
	}
	return n
}

// ReviewInput adds what a version 1 reviewer needs to converge (ADR-0021):
// the candidate and findings of the review before it, and whether this is
// the last round the attempts allow. Runner and the publication proof both
// call it, so the request they build is the same.
func ReviewInput(p Plan, extra map[string]any, previousCandidate, findings string, remaining int) {
	if p.Pipelines < 1 {
		return
	}
	if previousCandidate != "" {
		extra["previous_candidate"] = previousCandidate
		extra["previous_findings"] = findings
	}
	if remaining == 0 {
		extra["final_round"] = true
	}
}

// ConflictAllowance is how many attempts a version 1 plan gets for each
// conflicted replay before the correction draws on its budget (ADR-0021).
const ConflictAllowance = 2

// Charged counts the attempts used against the budget when a call that
// started with start used and had free attempts on top has budget-remaining
// used now. Free attempts are spent first.
func Charged(start, free, budget, remaining int) int {
	return start + max(0, budget-remaining-start-free)
}
