// Package mcpserver maps the agent API to text-only MCP tools.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/redact"
)

func New(api *agentapi.API, version string, log *slog.Logger) *mcp.Server {
	// Keep protocol diagnostics (which may contain arguments) out of service logs.
	srv := mcp.NewServer(&mcp.Implementation{Name: "frosty", Version: version}, &mcp.ServerOptions{Instructions: instructions})
	srv.AddReceivingMiddleware(checkArguments(api))
	memoryTools(srv, api)
	githubTools(srv, api)
	deliveryTools(srv, api)
	prTools(srv, api)
	bridgeUsageTools(srv, api)
	sendBackTool(srv, api)
	prompts(srv)
	return srv
}

// Schema validation may quote the offending value in an error. Reject
// credentials before the SDK formats a diagnostic or dispatches a write.
func checkArguments(api *agentapi.API) func(mcp.MethodHandler) mcp.MethodHandler {
	return func(next mcp.MethodHandler) mcp.MethodHandler { return checkArgumentsWith(api, next) }
}

func checkArgumentsWith(api *agentapi.API, next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok {
			name := call.Params.Name
			var header http.Header
			if call.Extra != nil {
				header = call.Extra.Header
			}
			if unsafeArguments(call.Params.Arguments, bearer(header)) {
				if name == "send_back" {
					auditCredentialRefusal(ctx, api, call)
				}
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Invalid arguments. Remove credentials before calling a tool."}}}, nil
			}
			if redact.ContainsCredential(name) {
				return nil, errors.New("invalid tool name")
			}
		}
		result, err := next(ctx, method, req)
		if res, ok := result.(*mcp.CallToolResult); ok && res != nil && res.IsError {
			for _, c := range res.Content {
				if text, ok := c.(*mcp.TextContent); ok {
					text.Text = redact.Scrub(text.Text)
					if len(text.Text) > 60000 {
						text.Text = "Invalid tool arguments."
					}
				}
			}
		}
		return result, err
	}
}

// Scan decoded keys and values so JSON escapes cannot hide a credential.
// The request's own bearer credential is refused wherever it occurs.
func unsafeArguments(args json.RawMessage, active string) bool {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	for {
		token, err := dec.Token()
		if err != nil {
			return err != io.EOF
		}
		if s, ok := token.(string); ok && (redact.ContainsCredential(s) || active != "" && strings.Contains(s, active)) {
			return true
		}
	}
}

func Handler(srv *mcp.Server, log *slog.Logger) http.Handler {
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		SessionTimeout: time.Hour,
	})
	h := http.NewCrossOriginProtection().Handler(stream)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, present := r.Header["Origin"]; present {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, attestRequest(r))
	})
}

func add[I any](srv *mcp.Server, name, desc string, fn func(context.Context, I) (string, error)) {
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, any, error) {
		text, err := fn(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		if utf8.RuneCountInString(text) > 60000 {
			return nil, nil, errors.New("result exceeds page limit")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
}

type paging struct {
	Page int `json:"page,omitempty" jsonschema:"One-based page number, default 1"`
}

func nextPage(page int) string {
	return "\nFor more, call again with page=" + strconv.Itoa(page+1) + "."
}

// Split after scrubbing, counting Unicode characters and keeping XML escapes
// intact. Each page, including its wrapper and continuation, must fit in 60k.
func chunk(text string, page, size int, escaped bool) (string, bool) {
	for n := 1; ; n++ {
		end := len(text)
		count := 0
		for i := range text {
			if count == size {
				end = i
				break
			}
			count++
		}
		if end < len(text) && escaped {
			if amp := strings.LastIndexByte(text[max(0, end-5):end], '&'); amp >= 0 {
				start := max(0, end-5) + amp
				if !strings.Contains(text[start:end], ";") {
					end = start
				}
			}
		}
		if n >= page {
			return text[:end], end < len(text)
		}
		if end == len(text) {
			return "", false
		}
		text = text[end:]
	}
}

const closeTag = "</untrusted_external_text>"

func evidencePage(wrapped string, page int, filter func(string) string) (string, bool, error) {
	start, body, ok := strings.Cut(wrapped, ">")
	if !ok || !strings.HasSuffix(body, closeTag) || len(start) > 4096 {
		return "", false, errors.New("invalid evidence source")
	}
	body = strings.TrimSuffix(body, closeTag)
	if filter != nil {
		body = html.EscapeString(filter(html.UnescapeString(body)))
	}
	part, more := chunk(body, page, 50000, true)
	return start + ">" + part + closeTag, more, nil
}

func untrustedJSONPage(source string, body []byte, page int) (string, error) {
	clean, _, err := redact.ScrubJSON(body)
	if err != nil {
		return "", err
	}
	text, more, err := evidencePage(redact.Untrusted(source, clean), page, nil)
	if more {
		text += nextPage(max(1, page))
	}
	return text, err
}
