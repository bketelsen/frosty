package mcpserver

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/tsauth"
)

// nodeHeader carries the node that WhoIs identified for one HTTP request. The
// handler deletes whatever a client sent under this name and sets its own,
// signed with a key that exists only in this process, so a client cannot
// assert a node. The tool reads it from the headers of the very request that
// carried the call: an MCP session outlives the request that created it, so
// the session's own identity proves nothing about a later call (ADR-0032).
const nodeHeader = "X-Frosty-Attested-Node"

var attestKey = func() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("random source unavailable")
	}
	return key
}()

func attest(node string) string {
	mac := hmac.New(sha256.New, attestKey)
	mac.Write([]byte(node))
	return base64.RawURLEncoding.EncodeToString([]byte(node)) + "." + hex.EncodeToString(mac.Sum(nil))
}

func attestedNode(h http.Header) string {
	enc, sig, ok := strings.Cut(h.Get(nodeHeader), ".")
	if !ok {
		return ""
	}
	node, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil || !utf8.Valid(node) {
		return ""
	}
	want, err := hex.DecodeString(sig)
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, attestKey)
	mac.Write(node)
	if !hmac.Equal(mac.Sum(nil), want) {
		return ""
	}
	return string(node)
}

// attestRequest returns r with a fresh node attestation. It runs inside the
// Tailscale middleware, so the context holds the identity of this request.
func attestRequest(r *http.Request) *http.Request {
	r = r.Clone(r.Context())
	r.Header.Del(nodeHeader)
	if id, ok := tsauth.FromContext(r.Context()); ok && id.Node != "" {
		r.Header.Set(nodeHeader, attest(id.Node))
	}
	return r
}

func bearer(h http.Header) string {
	auth := h.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

// auditCredentialRefusal records, for an authenticated delegate only, that a
// send_back call was refused because its arguments carried a credential. The
// arguments are never stored or echoed: only the task id they name, if it is
// a number, reaches the audit, with fixed values for everything else.
func auditCredentialRefusal(ctx context.Context, api *agentapi.API, call *mcp.CallToolRequest) {
	var header http.Header
	if call.Extra != nil {
		header = call.Extra.Header
	}
	// Each field is read alone, so one malformed field does not hide the rest.
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(call.Params.Arguments, &raw)
	var id int64
	var head, text string
	_ = json.Unmarshal(raw["task_id"], &id)
	_ = json.Unmarshal(raw["head_sha"], &head)
	var comments *string
	if json.Unmarshal(raw["comments"], &text) == nil {
		comments = &text
	}
	_ = api.RefuseCredentials(ctx, agentapi.Caller{Node: attestedNode(header), Credential: bearer(header)}, id, head, comments)
}

func sendBackTool(s *mcp.Server, a *agentapi.API) {
	type input struct {
		TaskID   int64  `json:"task_id" jsonschema:"The Frosty task that owns the pull request"`
		HeadSHA  string `json:"head_sha" jsonschema:"The full current head commit of the pull request"`
		Comments string `json:"comments" jsonschema:"The in-scope fixes to make, at most 8000 bytes, with no credentials"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "send_back",
		Description: "Send a Frosty-owned pull request back for in-scope fixes at its current head. Only the owner-delegated connection may call it; every other connection is refused. It never approves or merges, and Brian still reviews and merges. " +
			"Returns whether the correction is queued or waiting for Brian to give another attempt, and the task link.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
		var header http.Header
		if req != nil && req.Extra != nil {
			header = req.Extra.Header
		}
		caller := agentapi.Caller{Node: attestedNode(header), Credential: bearer(header)}
		res, err := a.SendBack(ctx, caller, in.TaskID, in.HeadSHA, in.Comments)
		if err != nil {
			return nil, nil, err
		}
		text, err := jsonResult(1)(res, nil)
		if err != nil {
			return nil, nil, errors.New("could not format result")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
}
