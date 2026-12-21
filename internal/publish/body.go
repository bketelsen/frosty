package publish

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

const outputLimit = 60000

func fenced(text string) string {
	block, _ := fitFence(text, outputLimit)
	return block
}

// Count both markers as the fence grows. Even a long run of backticks
// must fit together with its closing marker and the two newlines.
func fitFence(text string, budget int) (string, bool) {
	text = strings.TrimSpace(text)
	width, ticks, size := 3, 0, 0
	truncated := false
	for i, r := range text {
		if r == '`' {
			ticks++
		} else {
			ticks = 0
		}
		next := max(width, ticks+1)
		if size+1+2*next+2 > budget {
			text, truncated = text[:i], true
			break
		}
		width = next
		size++
	}
	if text == "" {
		return "", truncated
	}
	fence := strings.Repeat("`", width)
	return fence + "\n" + text + "\n" + fence, truncated
}

// The indexed parts are literal text, in order of retention priority.
// Reserve the metadata and separators first, then retry with room for
// the task link only if the complete output would overflow.
func output(link string, parts []string, priority ...int) string {
	budget := outputLimit - 2*(len(parts)-1)
	for i, part := range parts {
		if !slices.Contains(priority, i) {
			budget -= utf8.RuneCountInString(part)
		}
	}
	render := func(left int) (string, bool) {
		out := slices.Clone(parts)
		truncated := false
		for _, i := range priority {
			block, cut := fitFence(parts[i], left)
			out[i] = block
			left -= utf8.RuneCountInString(block)
			truncated = truncated || cut
		}
		return strings.Join(out, "\n\n"), truncated
	}
	if full, cut := render(budget); !cut {
		return full
	}
	notice := "\n\n… truncated; the full text is on the Frosty task page: " + link
	short, _ := render(budget - utf8.RuneCountInString(notice))
	return short + notice
}

func body(t store.Task, p proof.Plan, link string) string {
	spec := strings.ReplaceAll(p.Spec, "\r\n", "\n")
	var first []string
	for _, line := range strings.Split(strings.TrimSpace(spec), "\n") {
		if strings.TrimSpace(line) == "" {
			break
		}
		first = append(first, line)
	}
	rounds := "review rounds"
	if t.Round == 1 {
		rounds = "review round"
	}
	parts := []string{strings.Join(first, "\n"), t.PRSummary, "### Review", t.Summary,
		fmt.Sprintf("%d/%d attempts used · %d %s", t.AttemptsUsed, t.Allowed(), t.Round, rounds),
		"Plan fingerprint: `" + t.PlanDigest + "`", fmt.Sprintf("[Frosty task #%d](%s)", t.ID, link)}
	return output(link, parts, 0, 3, 1)
}

// checks are Frosty's check runs on the candidate. samePatchOf names the head
// a same-patch replay was published from without a replay review (ADR-0026):
// the runs then say what Frosty did not check on this head.
func checks(t store.Task, p proof.Plan, link, samePatchOf string) []github.CheckRun {
	acceptance, verdict := "Acceptance passed", "Verdict: approve"
	if samePatchOf != "" {
		acceptance = fmt.Sprintf("Same patch as %.7s, replayed onto the new base. Frosty did not run acceptance on this head; CI checks it.", samePatchOf)
		verdict = fmt.Sprintf("Verdict: approve (same patch as %.7s, not reviewed again)", samePatchOf)
	}
	return []github.CheckRun{
		{Name: "Frosty acceptance", HeadSHA: t.Candidate, DetailsURL: link, Summary: output(link, []string{acceptance, p.Check}, 1)},
		{Name: "Frosty review", HeadSHA: t.Candidate, DetailsURL: link, Summary: output(link, []string{verdict, t.Summary}, 1), Text: output(link, []string{t.PRSummary}, 0)},
	}
}
