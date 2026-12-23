package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/correction"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
	"github.com/bketelsen/frosty/internal/tsauth"
)

const (
	officeNode = "office"
	delegateCr = "frd_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	secretText = "SECRET-COMMENT-TEXT"
)

// conn is what one MCP client puts on every request. Tests change it between
// calls the way a different process reusing a session would.
type conn struct {
	mu     sync.Mutex
	node   string // what the fake WhoIs reports for this request
	bearer string
	extra  http.Header
}

func (c *conn) set(node, bearer string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.node, c.bearer = node, bearer
}

func (c *conn) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	r = r.Clone(r.Context())
	if c.node != "" {
		r.Header.Set("X-Test-Node", c.node)
	}
	if c.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	for k, v := range c.extra {
		r.Header[k] = v
	}
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

type sendBackEnv struct {
	f   *prtest.Fixture
	api *agentapi.API
	srv *httptest.Server
}

func newSendBackEnv(t *testing.T) *sendBackEnv {
	t.Helper()
	return newSendBackEnvIn(t, "your_review", 0)
}

func newSendBackEnvIn(t *testing.T, status string, attempts int) *sendBackEnv {
	t.Helper()
	return newSendBackEnvPlan(t, status, attempts, 5)
}

func newSendBackEnvPlan(t *testing.T, status string, attempts, version int) *sendBackEnv {
	t.Helper()
	f := prtest.NewPinned(t, "frostyard", status, attempts, version)
	f.Review = ""
	gh := ghread.App{Anonymous: ghread.Anonymous{APIURL: f.URL}, Client: f.Client}
	api := agentapi.New(f.Store, gh, nil, "test", nil)
	api.WithGitHubLogin("bketelsen")
	inner := Handler(New(api, "test", nil), nil)
	// The fake WhoIs: the test header stands in for the tailnet peer lookup.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if node := r.Header.Get("X-Test-Node"); node != "" {
			r = r.WithContext(tsauth.WithIdentity(r.Context(), tsauth.Identity{Login: "owner@example", Node: node}))
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return &sendBackEnv{f: f, api: api, srv: srv}
}

func (e *sendBackEnv) enable(t *testing.T) {
	t.Helper()
	sum := sha256.Sum256([]byte(delegateCr))
	if _, err := e.f.EnableDelegation(t.Context(), officeNode, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
}

func (e *sendBackEnv) connect(t *testing.T, node, bearer string) (*mcp.ClientSession, *conn) {
	t.Helper()
	c := &conn{node: node, bearer: bearer}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: c}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal("connect failed")
	}
	t.Cleanup(func() { cs.Close() })
	return cs, c
}

func (e *sendBackEnv) delegate(t *testing.T) *mcp.ClientSession {
	t.Helper()
	e.enable(t)
	cs, _ := e.connect(t, officeNode, delegateCr)
	return cs
}

func sendBack(t *testing.T, cs *mcp.ClientSession, head, comments string) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "send_back", Arguments: map[string]any{"task_id": 1, "head_sha": head, "comments": comments}})
	if err != nil {
		t.Fatalf("protocol error: %v", err)
	}
	text := ""
	for _, c := range res.Content {
		text += c.(*mcp.TextContent).Text
	}
	return text, res.IsError
}

func (e *sendBackEnv) task(t *testing.T) store.Task {
	t.Helper()
	task, err := e.f.Task(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (e *sendBackEnv) untouched(t *testing.T) {
	t.Helper()
	if task := e.task(t); task.Status != "your_review" || task.Round != 0 || task.Feedback != "" {
		t.Fatalf("task changed: %+v", task)
	}
}

func (e *sendBackEnv) audits(t *testing.T) []store.DelegateAudit {
	t.Helper()
	a, err := e.f.DelegateAudits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *sendBackEnv) refused(t *testing.T, cs *mcp.ClientSession, head, comments, code string) {
	t.Helper()
	text, isErr := sendBack(t, cs, head, comments)
	if !isErr {
		t.Fatalf("accepted: %s", text)
	}
	if strings.Contains(text, secretText) {
		t.Fatal("refusal echoed the comments")
	}
	audits := e.audits(t)
	if code != "" {
		if len(audits) == 0 || audits[len(audits)-1].Outcome != "refused: "+code {
			t.Fatalf("want audit refused: %s, got %+v (%s)", code, audits, text)
		}
	}
}

func TestSendBackIsOffByDefault(t *testing.T) {
	e := newSendBackEnv(t)
	cs, _ := e.connect(t, officeNode, delegateCr)
	text, isErr := sendBack(t, cs, prtest.Head, "fix "+secretText)
	if !isErr || !strings.Contains(text, "not available") {
		t.Fatal(text)
	}
	e.untouched(t)
	if len(e.audits(t)) != 0 {
		t.Fatal("unauthenticated call was audited")
	}
}

func TestSendBackDelegateStartsCorrection(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	text, isErr := sendBack(t, cs, prtest.Head, "handle the empty case "+secretText)
	if isErr {
		t.Fatal(text)
	}
	var out agentapi.SendBackResult
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(text)
	}
	if out.Outcome != "queued" || out.Task != "/tasks/1" || out.TaskID != 1 || strings.Contains(out.Message, "running now") {
		t.Fatalf("%+v", out)
	}
	task := e.task(t)
	if task.Status != "updating" || task.Round != 1 || !strings.HasPrefix(task.Feedback, correction.Notice) || !strings.HasSuffix(task.Feedback, "handle the empty case "+secretText) {
		t.Fatalf("task %+v", task)
	}
	steps, err := e.f.Steps(t.Context(), 1)
	if err != nil || len(steps) == 0 || steps[len(steps)-1].Name != "replay" || !strings.Contains(steps[len(steps)-1].Outcome, `"Kind":"send_back"`) {
		t.Fatal("no send_back replay", steps, err)
	}
	audits := e.audits(t)
	d, ok, _ := e.f.ActiveDelegation(t.Context())
	if len(audits) != 1 || !ok || audits[0].DelegationID != d.ID || audits[0].TaskID != 1 || audits[0].Head != prtest.Head ||
		audits[0].CommentsDigest != correction.Digest("handle the empty case "+secretText) || audits[0].Outcome != "queued" || audits[0].At.IsZero() {
		t.Fatalf("audit %+v", audits)
	}
	// Neither the text nor the credential is in the audit or the event log.
	for _, a := range audits {
		if strings.Contains(a.Outcome+a.Head+a.CommentsDigest, secretText) {
			t.Fatal("text in audit")
		}
	}
	events, _ := e.f.RecentEvents(t.Context(), 100)
	for _, ev := range events {
		if strings.Contains(ev.Subject+ev.Summary, secretText) || strings.Contains(ev.Subject+ev.Summary, delegateCr) {
			t.Fatal("secret in events")
		}
	}
	if len(e.f.Writes) != 0 {
		t.Fatalf("send_back wrote to GitHub: %v", e.f.Writes)
	}
}

func TestSendBackRefusesCallersThatAreNotTheDelegate(t *testing.T) {
	e := newSendBackEnv(t)
	e.enable(t)
	forged := http.Header{nodeHeader: {attest(officeNode)}}
	for name, c := range map[string]struct {
		node, bearer string
		extra        http.Header
	}{
		"same node no credential":    {officeNode, "", nil},
		"same node wrong credential": {officeNode, "frd_wrongwrongwrongwrongwrongwrongwrong", nil},
		"credential on wrong node":   {"phone", delegateCr, nil},
		"credential without node":    {"", delegateCr, nil},
		"forged node attestation":    {"", delegateCr, forged},
		"forged attest over other":   {"phone", delegateCr, forged},
	} {
		t.Run(name, func(t *testing.T) {
			cs, cn := e.connect(t, "", "")
			cn.extra = c.extra
			cn.set(c.node, c.bearer)
			text, isErr := sendBack(t, cs, prtest.Head, "fix "+secretText)
			if !isErr || !strings.Contains(text, "not available") {
				t.Fatal(text)
			}
			e.untouched(t)
		})
	}
	if len(e.audits(t)) != 0 {
		t.Fatal("non-delegate calls were audited as a delegate")
	}
}

func TestSendBackIsCheckedOnEveryRequest(t *testing.T) {
	e := newSendBackEnv(t)
	e.enable(t)
	cs, cn := e.connect(t, officeNode, delegateCr)
	// A session created by the delegate is reused by something that has no credential.
	cn.set(officeNode, "")
	e.refused(t, cs, prtest.Head, "fix", "")
	cn.set("phone", delegateCr)
	e.refused(t, cs, prtest.Head, "fix", "")
	e.untouched(t)
	// Revocation takes effect inside the same session.
	cn.set(officeNode, delegateCr)
	if _, err := e.f.RevokeDelegation(t.Context()); err != nil {
		t.Fatal(err)
	}
	text, isErr := sendBack(t, cs, prtest.Head, "fix")
	if !isErr || !strings.Contains(text, "not available") {
		t.Fatal(text)
	}
	e.untouched(t)
	// A new delegation does not revive the old credential.
	if _, err := e.f.EnableDelegation(t.Context(), officeNode, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if text, isErr := sendBack(t, cs, prtest.Head, "fix"); !isErr || !strings.Contains(text, "not available") {
		t.Fatal(text)
	}
	e.untouched(t)
}

func TestSendBackRefusals(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, e *sendBackEnv)
		head  string
		code  string
	}{
		"stale head":           {head: prtest.Moved, code: "stale_head"},
		"short head":           {head: prtest.Head[:7], code: "stale_head"},
		"head moved on GitHub": {head: prtest.Head, code: "stale_head", setup: func(t *testing.T, e *sendBackEnv) { e.f.Head = prtest.Moved }},
		"closed on GitHub":     {head: prtest.Head, code: "closed", setup: func(t *testing.T, e *sendBackEnv) { e.f.Closed = true }},
		"merged on GitHub":     {head: prtest.Head, code: "closed", setup: func(t *testing.T, e *sendBackEnv) { e.f.Merged = true }},
		"GitHub unavailable":   {head: prtest.Head, code: "live_unavailable", setup: func(t *testing.T, e *sendBackEnv) { e.f.PullStatus = 500 }},
		"target changed":       {head: prtest.Head, code: "target_changed", setup: func(t *testing.T, e *sendBackEnv) { e.f.BaseRef = "other" }},
		"fork head":            {head: prtest.Head, code: "target_changed", setup: func(t *testing.T, e *sendBackEnv) { e.f.HeadRepo = "someone/fork" }},
		"owner approved on GitHub": {head: prtest.Head, code: "already_approved", setup: func(t *testing.T, e *sendBackEnv) {
			e.f.Review = `{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":"` + prtest.Head + `"}`
		}},
		"approved in Frosty": {head: prtest.Head, code: "already_approved", setup: func(t *testing.T, e *sendBackEnv) {
			if err := e.f.RecordPRDecision(t.Context(), e.f.PR, nil); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newSendBackEnv(t)
			cs := e.delegate(t)
			if c.setup != nil {
				c.setup(t, e)
			}
			before := e.task(t)
			e.refused(t, cs, c.head, "fix "+secretText, c.code)
			if after := e.task(t); after.Status != before.Status || after.Round != before.Round || after.Feedback != before.Feedback {
				t.Fatalf("task changed: %+v", after)
			}
		})
	}
}

func approvedAtHead(state string) string {
	return `{"user":{"login":"bketelsen"},"state":"` + state + `","commit_id":"` + prtest.Head + `"}`
}

func TestSendBackRefusesEffectiveApprovalAndUnreadableReviews(t *testing.T) {
	cases := map[string]struct {
		raw, code string
	}{
		"approval then comment":        {"[" + approvedAtHead("APPROVED") + "," + approvedAtHead("COMMENTED") + "]", "already_approved"},
		"null review list":             {"null", "live_unavailable"},
		"unknown state":                {"[" + approvedAtHead("SOMETHING") + "]", "live_unavailable"},
		"malformed":                    {"{", "live_unavailable"},
		"null entry":                   {"[null]", "live_unavailable"},
		"entry without login":          {`[{"state":"COMMENTED","commit_id":"` + prtest.Head + `"}]`, "live_unavailable"},
		"entry without state":          {`[{"user":{"login":"someone"}}]`, "live_unavailable"},
		"approval no commit id":        {`[{"user":{"login":"bketelsen"},"state":"APPROVED"}]`, "live_unavailable"},
		"approval invalid commit id":   {`[{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":"not-a-commit-id"}]`, "live_unavailable"},
		"approval uppercase commit id": {`[{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":"` + strings.ToUpper(prtest.Head) + `"}]`, "live_unavailable"},
		"change request bad commit id": {`[{"user":{"login":"bketelsen"},"state":"CHANGES_REQUESTED","commit_id":"x"}]`, "live_unavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newSendBackEnv(t)
			cs := e.delegate(t)
			e.f.ReviewsRaw = c.raw
			e.refused(t, cs, prtest.Head, "fix "+secretText, c.code)
			e.untouched(t)
		})
	}
	// An approval that a later change request or dismissal replaced is not in force.
	for _, state := range []string{"CHANGES_REQUESTED", "DISMISSED"} {
		t.Run("approval then "+state, func(t *testing.T) {
			e := newSendBackEnv(t)
			cs := e.delegate(t)
			e.f.ReviewsRaw = "[" + approvedAtHead("APPROVED") + "," + approvedAtHead(state) + "," + approvedAtHead("COMMENTED") + "]"
			if text, isErr := sendBack(t, cs, prtest.Head, "fix"); isErr {
				t.Fatal(text)
			}
		})
	}
}

func TestSendBackRefusesRevocationDuringLiveRead(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	e.f.OnPull = func(reads int) {
		if reads == 1 {
			if _, err := e.f.RevokeDelegation(context.WithoutCancel(t.Context())); err != nil {
				t.Error(err)
			}
		}
	}
	text, isErr := sendBack(t, cs, prtest.Head, "fix "+secretText)
	if !isErr || !strings.Contains(text, "not available") {
		t.Fatalf("revoked delegate accepted: %s", text)
	}
	e.untouched(t)
	if a := e.audits(t); len(a) != 0 {
		t.Fatalf("%+v", a)
	}
}

// A push or a close while the review pages are read is seen by the final
// read of the pull request, with no local notification.
func TestSendBackSeesPullChangeDuringReviewRead(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *prtest.Fixture)
		code   string
	}{
		"push":   {func(f *prtest.Fixture) { f.Head = prtest.Moved }, "stale_head"},
		"close":  {func(f *prtest.Fixture) { f.Closed = true }, "closed"},
		"retarg": {func(f *prtest.Fixture) { f.BaseRef = "other" }, "target_changed"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSendBackEnv(t)
			cs := e.delegate(t)
			e.f.OnPull = func(reads int) {
				if reads == 2 {
					c.change(e.f)
				}
			}
			e.refused(t, cs, prtest.Head, "fix "+secretText, c.code)
			e.untouched(t)
			if e.f.PullReads != 2 {
				t.Fatalf("pull read %d times", e.f.PullReads)
			}
		})
	}
}

func TestSendBackAuditsOnlyValidatedHeads(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	for _, head := range []string{"short-text", "abc", strings.Repeat("A", 40), "line\nbreak", strings.Repeat("a", 65), ""} {
		e.refused(t, cs, head, "fix", "stale_head")
	}
	for _, a := range e.audits(t) {
		if a.Head != "invalid" {
			t.Fatalf("caller text reached the audit: %q", a.Head)
		}
	}
	// A well-formed head that is only stale is recorded as given.
	e.refused(t, cs, prtest.Moved, "fix", "stale_head")
	if a := e.audits(t); a[len(a)-1].Head != prtest.Moved {
		t.Fatal(a[len(a)-1])
	}
}

func TestSendBackAuditsCredentialRefusalForTheDelegateOnly(t *testing.T) {
	e := newSendBackEnv(t)
	e.enable(t)
	leaked := "ghp_" + strings.Repeat("a", 30)
	call := func(cs *mcp.ClientSession) string {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "send_back", Arguments: map[string]any{"task_id": 1, "head_sha": prtest.Head, "comments": "use " + leaked}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatal("accepted a credential")
		}
		text := ""
		for _, c := range res.Content {
			text += c.(*mcp.TextContent).Text
		}
		return text
	}
	other, _ := e.connect(t, "phone", delegateCr)
	if text := call(other); strings.Contains(text, leaked) {
		t.Fatal("echoed")
	}
	if len(e.audits(t)) != 0 {
		t.Fatal("non-delegate refusal was audited")
	}
	cs, _ := e.connect(t, officeNode, delegateCr)
	if text := call(cs); strings.Contains(text, leaked) {
		t.Fatal("echoed")
	}
	a := e.audits(t)
	if len(a) != 1 || a[0].Outcome != "refused: comments_invalid" || a[0].TaskID != 1 || a[0].Head != prtest.Head || a[0].CommentsDigest != correction.Digest("use "+leaked) {
		t.Fatalf("%+v", a)
	}
	if strings.Contains(a[0].Outcome+a[0].Head+a[0].CommentsDigest, "ghp_") {
		t.Fatal("credential in audit")
	}
	e.untouched(t)
}

func TestSendBackAllowsOnlyReviewStatuses(t *testing.T) {
	for status, ok := range map[string]bool{"your_review": true, "ci_failed": true, "approved": false, "merging": false, "running": false, "stale_base": false, "ci": false, "needs_scope": false, "updating": false} {
		t.Run(status, func(t *testing.T) {
			e := newSendBackEnvIn(t, status, 0)
			cs := e.delegate(t)
			text, isErr := sendBack(t, cs, prtest.Head, "fix")
			if isErr == ok {
				t.Fatalf("status %s: %s", status, text)
			}
			if !ok && e.task(t).Status != status {
				t.Fatal("task moved")
			}
		})
	}
}

func TestSendBackRefusesExternalPR(t *testing.T) {
	f := prtest.NewExternal(t, "frostyard", false)
	id, err := f.AdoptExternalPR(t.Context(), store.ExternalPR{Repo: f.PR.Repo, Title: "Bump", URL: f.PR.URL, Branch: "frosty/looks-like-ours", BaseBranch: "main", Head: prtest.Head, MergeBase: prtest.MergeBase, Number: f.PR.Number}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	api := agentapi.New(f.Store, ghread.App{Anonymous: ghread.Anonymous{APIURL: f.URL}, Client: f.Client}, nil, "test", nil)
	api.WithGitHubLogin("bketelsen")
	sum := sha256.Sum256([]byte(delegateCr))
	if _, err := f.EnableDelegation(t.Context(), officeNode, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	_, err = api.SendBack(t.Context(), agentapi.Caller{Node: officeNode, Credential: delegateCr}, id, prtest.Head, "fix")
	if err == nil || !strings.Contains(err.Error(), "did not create") {
		t.Fatal(err)
	}
	if task, _ := f.Task(t.Context(), id); task.Status != "your_review" {
		t.Fatal("external task moved", task.Status)
	}
}

func TestSendBackRefusesBadComments(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	for name, comments := range map[string]string{
		"empty":       "",
		"blank":       " \n\t ",
		"oversized":   strings.Repeat("x", correction.MaxDelegatedComments+1),
		"bearer":      "use Bearer abcdefghijklmnopqrstuvwxyz0123456789",
		"credential":  "token ghp_" + strings.Repeat("a", 30),
		"delegate cr": "here: " + delegateCr,
	} {
		t.Run(name, func(t *testing.T) {
			text, isErr := sendBack(t, cs, prtest.Head, comments)
			if !isErr || strings.Contains(text, "abcdefghijklmnopqrstuvwxyz0123456789") || strings.Contains(text, delegateCr) {
				t.Fatalf("%v %q", isErr, text)
			}
			e.untouched(t)
		})
	}
	for _, a := range e.audits(t) {
		if strings.Contains(a.Outcome, "ghp_") {
			t.Fatal("credential in audit")
		}
	}
}

func TestSendBackAtMostOneRoundPerHead(t *testing.T) {
	e := newSendBackEnv(t)
	e.enable(t)
	const callers = 8
	var wg sync.WaitGroup
	results := make(chan bool, callers)
	for range callers {
		cs, _ := e.connect(t, officeNode, delegateCr)
		wg.Go(func() {
			_, isErr := sendBack(t, cs, prtest.Head, "fix once")
			results <- !isErr
		})
	}
	wg.Wait()
	close(results)
	accepted := 0
	for ok := range results {
		if ok {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("%d calls accepted", accepted)
	}
	if task := e.task(t); task.Round != 1 || task.Status != "updating" {
		t.Fatalf("task %+v", task)
	}
	queued := 0
	for _, a := range e.audits(t) {
		if a.Outcome == "queued" {
			queued++
		}
	}
	steps, _ := e.f.Steps(t.Context(), 1)
	replays := 0
	for _, s := range steps {
		if s.Name == "replay" {
			replays++
		}
	}
	if queued != 1 || replays != 1 {
		t.Fatalf("queued %d, replays %d", queued, replays)
	}
	// A repeated submission of the same head is refused too.
	cs, _ := e.connect(t, officeNode, delegateCr)
	if _, isErr := sendBack(t, cs, prtest.Head, "fix once"); !isErr {
		t.Fatal("replay accepted")
	}
}

func TestSendBackRacesApproval(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	// The owner's approval lands while the live read is in flight.
	e.f.OnPull = func(int) {
		if err := e.f.RecordPRDecision(context.WithoutCancel(t.Context()), e.f.PR, nil); err != nil {
			t.Error(err)
		}
	}
	text, isErr := sendBack(t, cs, prtest.Head, "fix")
	if !isErr {
		t.Fatalf("send back won after approval: %s", text)
	}
	if task := e.task(t); task.Status != "approved" || task.Round != 0 {
		t.Fatalf("approval was overridden: %+v", task)
	}
	audits := e.audits(t)
	if len(audits) != 1 || audits[0].Outcome != "refused: unavailable" {
		t.Fatalf("%+v", audits)
	}
}

func TestSendBackWaitsForAnApprovalInProgress(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	unlock := e.f.LockPRDecision()
	done := make(chan bool, 1)
	go func() {
		_, isErr := sendBack(t, cs, prtest.Head, "fix")
		done <- !isErr
	}()
	if err := e.f.RecordPRDecision(t.Context(), e.f.PR, nil); err != nil {
		t.Fatal(err)
	}
	unlock()
	if <-done {
		t.Fatal("send back accepted after approval")
	}
	if task := e.task(t); task.Status != "approved" {
		t.Fatal(task.Status)
	}
}

func TestSendBackAtExhaustedBudgetWaitsForOwner(t *testing.T) {
	e := newSendBackEnvIn(t, "your_review", 4)
	cs := e.delegate(t)
	task := e.task(t)
	if task.AttemptsUsed != task.Budget {
		t.Fatal("fixture budget", task.Budget)
	}
	text, isErr := sendBack(t, cs, prtest.Head, "one more thing "+secretText)
	if isErr {
		t.Fatal(text)
	}
	var out agentapi.SendBackResult
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(out.Message)
	if out.Outcome != "waiting_for_owner" || !strings.Contains(lower, "waiting for brian") || !strings.Contains(lower, "nothing is running") || out.Task != "/tasks/1" {
		t.Fatalf("%+v", out)
	}
	got := e.task(t)
	if got.Status != "needs_scope" || got.AttemptsUsed != task.Budget || got.Granted != 0 || got.Budget != task.Budget || !strings.HasSuffix(got.Feedback, secretText) {
		t.Fatalf("task %+v", got)
	}
	if a := e.audits(t); len(a) != 1 || a[0].Outcome != "waiting_for_owner" {
		t.Fatalf("%+v", a)
	}
}

func TestSendBackToolArgumentsAreNotLogged(t *testing.T) {
	// The tool's text never carries the credential, even when asked to fail.
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	text, _ := sendBack(t, cs, "not-a-head", "fix")
	if strings.Contains(text, delegateCr) {
		t.Fatal("credential in output")
	}
}

func TestInstructionsKeepEveryProhibitionAndNameTheException(t *testing.T) {
	for _, want := range []string{"cannot approve, deny, merge, answer stage questions or change settings", "send_back", "never approves or merges", "queued is not running", "waiting_for_owner"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
}

func TestSendBackRefusesLegacyPlan(t *testing.T) {
	e := newSendBackEnvPlan(t, "your_review", 0, 4)
	cs := e.delegate(t)
	e.refused(t, cs, prtest.Head, "fix "+secretText, "legacy_plan")
	e.untouched(t)
}

func TestSendBackRefusesActiveCredentialAnywhere(t *testing.T) {
	e := newSendBackEnv(t)
	cs := e.delegate(t)
	for _, comments := range []string{"prefix" + delegateCr, "word" + delegateCr + "suffix", strings.ReplaceAll(delegateCr, "frd_", "frd_") + " x"} {
		text, isErr := sendBack(t, cs, prtest.Head, comments)
		if !isErr || strings.Contains(text, delegateCr) || strings.Contains(text, "0123456789abcdef") {
			t.Fatalf("accepted or echoed: %s", text)
		}
	}
	// In the head argument too.
	if text, isErr := sendBack(t, cs, "x"+delegateCr, "fix"); !isErr || strings.Contains(text, delegateCr) {
		t.Fatal(text)
	}
	for _, a := range e.audits(t) {
		if strings.Contains(a.Head+a.CommentsDigest+a.Outcome, "frd_") || a.Outcome != "refused: comments_invalid" {
			t.Fatalf("%+v", a)
		}
	}
	e.untouched(t)
}
