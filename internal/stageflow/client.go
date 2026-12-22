// Package stageflow drives the Stageflow Host over its Streamable HTTP MCP endpoint.
package stageflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/config"
)

type Client struct {
	endpoint string
	http     *http.Client
	log      *slog.Logger
	redact   func(string) string

	mu      sync.Mutex // Only initialization and replacement, never long polls.
	session *mcp.ClientSession
}

func NewFromConfig(cfg config.Stageflow, hc *http.Client, log *slog.Logger) (*Client, error) {
	var token string
	if cfg.TokenFile != "" {
		var err error
		token, err = config.ReadSecret(cfg.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("stageflow.token_file: %w", err)
		}
	}
	return New(cfg.MCPURL, token, hc, log), nil
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func New(url, token string, hc *http.Client, log *slog.Logger) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	client := *hc
	client.Timeout = 150 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := hc.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		// ClientSession.Close sends a DELETE with a five-second SDK deadline.
		if (r.Method != http.MethodPost && r.Method != http.MethodDelete) || r.URL.RequestURI() != "/mcp" || r.URL.User != nil || r.URL.Fragment != "" {
			return nil, errors.New("stageflow: expected POST or DELETE to bare /mcp")
		}
		r = r.Clone(r.Context())
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return base.RoundTrip(r)
	})
	return &Client{endpoint: url, http: &client, log: log, redact: func(s string) string {
		if token == "" {
			return s
		}
		return strings.ReplaceAll(s, token, "[redacted]")
	}}
}

func (c *Client) connect(ctx context.Context) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		client := mcp.NewClient(&mcp.Implementation{Name: "frosty", Version: "1"}, nil)
		tr := &mcp.StreamableClientTransport{Endpoint: c.endpoint, HTTPClient: c.http, DisableStandaloneSSE: true, MaxRetries: -1}
		session, err := client.Connect(ctx, tr, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if err != nil {
			return nil, err
		}
		c.session = session
	}
	return c.session, nil
}

func (c *Client) Close() {
	c.mu.Lock()
	old := c.session
	c.session = nil
	c.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// The SDK skips DELETE on a 404. Still attempt cleanup for that session in
// case the 404 came from an intermediary and the Host retained the session.
func (c *Client) deleteMissingSession(session *mcp.ClientSession) {
	if session.ID() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Session-Id", session.ID())
	req.Header.Set("Mcp-Protocol-Version", session.InitializeResult().ProtocolVersion)
	if resp, err := c.http.Do(req); err == nil {
		resp.Body.Close()
	}
}

func (c *Client) call(ctx context.Context, name string, args, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		session, err := c.connect(ctx)
		if err != nil {
			break
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err == nil {
			return c.decode(result, out)
		}
		missing := errors.Is(err, mcp.ErrSessionMissing)
		reconnect := missing || errors.Is(err, mcp.ErrConnectionClosed)
		var networkErr *url.Error
		if !reconnect && (ctx.Err() != nil || !errors.As(err, &networkErr)) {
			break
		}

		c.mu.Lock()
		owned := c.session == session
		if owned {
			c.session = nil
		}
		c.mu.Unlock()
		if owned {
			session.Close()
			if missing {
				c.deleteMissingSession(session)
			}
		}
		// Do not replay mutations whose replies may have been lost.
		if name == "start_run" || name == "answer_gate" || !reconnect {
			break
		}
		if c.log != nil {
			c.log.Debug("Stageflow session lost")
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Transport diagnostics can include arbitrary response text.
	return fmt.Errorf("stageflow: %s MCP request failed", name)
}

func (c *Client) decode(result *mcp.CallToolResult, out any) error {
	if len(result.Content) != 1 {
		return errors.New("stageflow: expected one text block")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return errors.New("stageflow: expected text")
	}
	raw := []byte(text.Text)
	var failure struct {
		Message *string `json:"error"`
		Code    string
		Status  int
	}
	if json.Unmarshal(raw, &failure) == nil && failure.Message != nil {
		return &Rejection{c.redact(*failure.Message), c.redact(failure.Code), failure.Status}
	}
	if result.IsError {
		return fmt.Errorf("%w: %s", ErrInvalidRequest, c.redact(text.Text))
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("stageflow: invalid tool result")
	}
	return nil
}

func (c *Client) StartRun(ctx context.Context, r StartRequest) (StartResult, error) {
	var out StartResult
	err := c.call(ctx, "start_run", r, &out)
	var rejection *Rejection
	if errors.As(err, &rejection) {
		return StartResult{}, err
	}
	if errors.Is(err, ErrInvalidRequest) {
		return StartResult{}, fmt.Errorf("%w: %w", ErrUncertain, err)
	}
	if err != nil || out.RunID == "" {
		return StartResult{}, ErrUncertain
	}
	return out, nil
}

func (c *Client) GetRun(ctx context.Context, runID string) (Run, error) {
	var out Run
	err := c.call(ctx, "get_run", map[string]any{"runId": runID}, &out)
	c.dropUnsafeUsage(&out)
	return out, err
}

// dropUnsafeUsage discards a breakdown whose model name holds this client's
// bearer. A bare token has no format for redact.Scrub to match while decoding.
// Call it before returning any decoded run, even one with an error.
func (c *Client) dropUnsafeUsage(run *Run) {
	for i := range run.Stages {
		usage := run.Stages[i].Usage
		if usage == nil {
			continue
		}
		for _, m := range usage.Models {
			if c.redact(m.Model) != m.Model {
				run.Stages[i].Usage = nil
				break
			}
		}
	}
}

func (c *Client) FindRunByTaskID(ctx context.Context, taskID string, since time.Time, pipeline ...string) (string, bool, error) {
	var out struct{ Runs []Run }
	args := map[string]any{}
	if len(pipeline) > 0 && pipeline[0] != "" {
		args["pipeline"] = pipeline[0]
	}
	if !since.IsZero() {
		args["since"] = since.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	}
	if err := c.call(ctx, "get_run", args, &out); err != nil {
		return "", false, err
	}
	if out.Runs == nil {
		return "", false, errors.New("stageflow: missing run list")
	}
	for _, run := range out.Runs {
		if run.TaskID == taskID {
			if run.ID == "" {
				return "", false, errors.New("stageflow: missing run ID")
			}
			return run.ID, true, nil
		}
	}
	return "", false, nil
}

func (c *Client) WaitRun(ctx context.Context, runID, until string) (WaitResult, error) {
	for {
		out, err := c.PollRun(ctx, runID, until)
		if err != nil || out.Reason != "timeout" {
			return out, err
		}
	}
}

// PollRun performs one long poll, allowing a caller to retry each poll independently.
func (c *Client) PollRun(ctx context.Context, runID, until string) (WaitResult, error) {
	var out WaitResult
	err := c.call(ctx, "wait_run", map[string]any{"runId": runID, "until": until, "timeout_ms": 120000}, &out)
	c.dropUnsafeUsage(&out.Run)
	if err != nil || out.Reason != "timeout" {
		return out, err
	}
	// After a restart the run remains running, but an interrupted
	// stage cannot satisfy any wait predicate without operator action.
	if len(out.Run.Stages) == 0 {
		out.Run, err = c.GetRun(ctx, runID)
		if err != nil {
			return out, err
		}
	}
	for _, stage := range out.Run.Stages {
		if stage.Status == "interrupted" {
			return out, &ErrInterrupted{RunID: runID, StageID: stage.ID}
		}
	}
	return out, nil
}

func (c *Client) Verification(ctx context.Context, runID, stageID string) (Verification, error) {
	var v Verification
	err := c.call(ctx, "get_stage", map[string]any{"runId": runID, "stageId": stageID, "view": "verification"}, &v)
	return v, err
}

func (c *Client) Envelope(ctx context.Context, runID, stageID string, attempt int) (Envelope, error) {
	var out struct{ Envelope Envelope }
	err := c.call(ctx, "get_stage", map[string]any{"runId": runID, "stageId": stageID, "attempt": attempt, "view": "envelope"}, &out)
	return out.Envelope, err
}

func (c *Client) Artifact(ctx context.Context, runID, path string) (string, error) {
	var out struct{ Content *string }
	if err := c.call(ctx, "run_files", map[string]any{"runId": runID, "path": path, "view": "artifact"}, &out); err != nil {
		return "", err
	}
	if out.Content == nil {
		return "", errors.New("stageflow: missing text artifact")
	}
	return *out.Content, nil
}

func (c *Client) CancelRun(ctx context.Context, runID, reason string) error {
	var out struct{ OK bool }
	if err := c.call(ctx, "cancel_run", map[string]any{"runId": runID, "reason": reason}, &out); err != nil {
		return err
	}
	if !out.OK {
		return errors.New("stageflow: cancellation not confirmed")
	}
	return nil
}
