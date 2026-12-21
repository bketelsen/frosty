package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const writeDraftPrompt = `How to write a Frosty draft: a title and a spec.

Titles
- Every draft's title must be a Conventional Commits header: type(scope): description. Examples: feat(textutil): add Truncate, fix(updex): handle empty manifest.
- The scope is optional.
- The type is one of feat, fix, docs, refactor, perf, test, build, ci, chore or revert.
- Keep the description short, lowercase and in the imperative mood, with no trailing period.
- Frosty's limit is 72 characters for a title.
- The title becomes the PR title and the squash-merge commit message.

Specs
- Describe the outcome, the scope and the acceptance criteria. Give an acceptance check command. Leave the approach to the implementer.
- The coder and the reviewer see different things, and the coder sees less. The coder works only in the target repository's checkout and can't read other repositories. The reviewer can run tools the coder doesn't have. Write every spec so the coder can meet it from that checkout alone, and so the reviewer has nothing to judge against that the coder couldn't see.
- Keep the spec inside the target repository. Never point the coder at a file, workflow or behaviour in another repository. If something elsewhere is the model, paste it into the spec: the file, or the exact part of it that matters.
- Say how parity is reached, not just that it must be. "Match X's behaviour" gets read as exact parity. A coder who can't see X reimplements it, and the reviewer then finds a new difference every round. Name the mechanism that makes the result match: the same action or library at the same pinned version, with the same inputs. Forbid a hand-written replacement. Tell the reviewer to check the mechanism rather than hunt for edge cases.
- Require a check that understands the file type. Text matching in tests can pass on a file the real consumer rejects. For config, require the real loader or linter.
- Give the coder a way out of a conflict. If a repository rule may clash with the reference, say the repository's rule wins and the PR description must explain the difference.
- Name the mechanism for anything with concurrency, retries or a lifecycle. An outcome such as "show the error", "can't post twice" or "close the PR" leaves the reviewer free to find another interleaving every round. Say exactly how it works: which existing function to call, the order of reads and writes, which guard stops a stale write, which context saves the result. Prefer an existing pattern in the repository and point to it. Add an "Accepted outcomes" table that lists every situation and its outcome, and say outright which imperfections are accepted. End with a "For the reviewer" section: check that the named mechanism was built, judge against the table, and treat a case outside it as blocking only if it breaks a safety rule you name. The same goes for anything a page shows from history, such as "the last review" or "the failing output": name the record it comes from and the rule that picks it (for example, the highest-ID step of a given name). Say which fields it must not use. Never require a test to cover everything the code could ever produce, such as every event kind or every status built at runtime. Give a rule with a fallback, and test the rule. Keep browser state that has to survive live page updates (busy buttons, timers, open sections, action results) out of layout tasks. Give it its own task that names the mechanism.
- Check each promised outcome against the mechanism, including mid-flight. For every row of the "Accepted outcomes" table, walk through the named mechanism step by step. Do it again for the case where the task, PR or record changes while the operation is still running. If the mechanism can't produce the outcome, change one of them before you submit. Prefer a "last outcome wins" rule (overwrite on every finish, clear on success, hide by status) to comparing timestamps. If you add a field to a stored struct, find every place that serializes that struct (for example an API response that embeds it) and say in the table whether the field appears there. If you ask for an injected clock, name where it goes, and don't ask for clock control of a value that's only displayed.
- Check every claim about today's code, and say what a redaction rule covers. Before you write "as X does", read X and describe what it actually does. For a rule such as "scrub stored text" or "escape user input", list the fields it covers and the identifiers it leaves alone, such as repository names, record keys, refs and URLs in links. Say that identifiers keep today's handling, and put that in the "Accepted outcomes" table. Never build an identifier, such as an element ID, a link target or an action's payload, from scrubbed text or from a row's position. Scrubbing can make two records' text equal, and positions shift when a record is added.
- Name the encoder whenever stored text goes into markup, a payload or a URL. For a record key in a JSON payload, for example, say "json.Marshal through a template function named payload" and name the file where it's registered. Allow the file where the encoder has to live, and forbid hand-built JSON and other escapers. Tell the reviewer that any value the named encoder round-trips is correct by construction, and limit the character tests to two or three named values.
- Make the path rules agree with the tests. If a spec forbids changing a directory, say whether its test files are allowed, and never ask for a test that can only live there. "Don't change internal/x" next to "use internal/x's test pattern" gets read both ways, and one reviewer approves what the next one blocks.
- Keep the specs in a batch consistent. Before you submit a batch, list every behaviour that more than one task touches. Examples are a status transition, a shared function, a template or a test's expectations. State the shared rule in the same words in each of those specs. Every task in a batch starts from the same base, so order inside a batch doesn't sequence their code. Put tasks that edit the same files, or build on each other, in separate batches, and submit the later batch after the earlier one merges. Or merge them into one task. Two specs that each pass review alone can still break main together.
- Frosty doesn't change files under .github/workflows/. Leave workflow edits to the owner, and say so in the spec.`

const planWeekPrompt = "How to plan a week of work with Frosty.\n\n" + recommendations

func prompts(srv *mcp.Server) {
	addPrompt(srv, "write-draft", "How to write a draft's title and spec so the coder and the reviewer can both work from them.", writeDraftPrompt)
	addPrompt(srv, "plan-week", "How to plan a week of work: read-only first, a short list of outcomes, no work started.", planWeekPrompt)
}

func addPrompt(srv *mcp.Server, name, desc, text string) {
	srv.AddPrompt(&mcp.Prompt{Name: name, Description: desc}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Description: desc, Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}}}, nil
	})
}
