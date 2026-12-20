package mcpserver

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

type prReader struct{ reader }

func (prReader) JSON(_ context.Context, _, path string, _ url.Values, out any) (bool, error) {
	body := `[{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":"` + prtest.Head + `","body":"private review"}]`
	if strings.HasSuffix(path, "/files") {
		body = `[{"filename":"a<file>","additions":5,"deletions":1,"patch":"private diff"}]`
	}
	return false, json.Unmarshal([]byte(body), out)
}
func TestPRToolsReturnOnlyMetadata(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	api := agentapi.New(f.Store, prReader{}, nil, "test", nil)
	api.WithGitHubLogin("bketelsen")
	cs := connectTo(t, New(api, "test", nil))
	for _, name := range []string{"list_prs", "get_pr"} {
		var args map[string]any
		if name == "get_pr" {
			args = map[string]any{"repo": f.PR.Repo, "number": 42}
		}
		out := call(t, cs, name, args, false)
		for _, v := range []string{prtest.Head, "APPROVED", "passed", "open", f.PR.URL, "untrusted_external_text", "github:frostyard/sled/pulls/42"} {
			if !strings.Contains(out, v) {
				t.Error(name, "missing", v)
			}
		}
		if strings.Contains(out, "private") || strings.Contains(out, "patch") || strings.Contains(out, "<file>") || name == "get_pr" && (!strings.Contains(out, "additions") || !strings.Contains(out, "file")) {
			t.Error(name, "unsafe or missing file summary")
		}
	}
	call(t, cs, "get_pr", map[string]any{"repo": "frostyard/sled", "number": 43}, true)
}
