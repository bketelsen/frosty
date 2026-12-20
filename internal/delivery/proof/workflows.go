package proof

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/bketelsen/frosty/internal/redact"
)

// workflowDir is the directory GitHub refuses to let an App without the
// Workflows permission change (ADR-0018).
const workflowDir = ".github/workflows/"

// WorkflowPaths returns the paths under .github/workflows in the output of
// `git diff --name-status`, the implement pipeline's changes check. Both
// sides of a rename count, and so does a deletion: GitHub refuses each.
func WorkflowPaths(changes string) []string {
	var out []string
	for line := range strings.SplitSeq(changes, "\n") {
		fields := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(fields) < 2 {
			continue
		}
		for _, path := range fields[1:] {
			// Git quotes unusual paths with C-style escapes, which Go's
			// string literal syntax shares.
			if strings.HasPrefix(path, `"`) {
				if unquoted, err := strconv.Unquote(path); err == nil {
					path = unquoted
				}
			}
			if strings.HasPrefix(path, workflowDir) {
				out = append(out, path)
			}
		}
	}
	return out
}

// WorkflowRefusal is the reason a task stops when its candidate changes
// workflow files.
func WorkflowRefusal(paths []string) string {
	first := redact.Scrub(paths[0])
	if len(paths) > 1 {
		first = fmt.Sprintf("%s and %d more workflow files", first, len(paths)-1)
	}
	return "The change edits " + first + ". Frosty does not publish workflow changes; make this one by hand"
}
