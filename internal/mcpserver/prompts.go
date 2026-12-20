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
