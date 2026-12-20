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
