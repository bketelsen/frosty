package web

import (
	"bufio"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

func testServer(t *testing.T) (*store.Store, http.Handler) {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return st, s.Handler()
}

func identified(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := tsauth.Identity{Login: "brian@example", Node: "workstation"}
		h.ServeHTTP(w, r.WithContext(tsauth.WithIdentity(r.Context(), id)))
	})
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestWorkPageRenders(t *testing.T) {
	_, h := testServer(t)
	w := get(identified(h), "/")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("got %d %v", w.Code, w.Header())
	}
	for _, want := range []string{"Frosty", "brian@example · workstation", `data-init="@get('/live/work')"`, `id="needs-you"`, `id="running"`, `id="queued"`, `id="activity"`, `id="live"`, "Nothing needs you."} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestHandlerRequiresIdentity(t *testing.T) {
	_, h := testServer(t)
	for _, path := range []string{"/", "/static/app.css", "/live/work"} {
		if w := get(h, path); w.Code != 403 {
			t.Errorf("%s: status %d", path, w.Code)
		}
	}
}

func TestWorkPageEscapesEventText(t *testing.T) {
	st, h := testServer(t)
	if _, err := st.AppendEvent(t.Context(), store.Event{Summary: "<script>alert(1)</script>"}); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/").Body.String()
	if strings.Contains(body, "<script>alert(1)") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("event was not escaped")
	}
}

func openStream(t *testing.T, h http.Handler) (*bufio.Reader, context.CancelFunc) {
	t.Helper()
	return openStreamAt(t, h, "/live/work")
}

func openStreamAt(t *testing.T, h http.Handler, path string) (*bufio.Reader, context.CancelFunc) {
	t.Helper()
	srv := httptest.NewServer(identified(h))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream: %s %v", resp.Status, resp.Header)
	}
	return bufio.NewReader(resp.Body), cancel
}

func readPatch(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	var frame strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(line) == "" {
			if frame.Len() == 0 {
				continue // SSE permits extra blank lines between events.
			}
			break
		}
		frame.WriteString(line)
	}
	if !strings.Contains(frame.String(), "datastar-patch-elements") {
		t.Fatalf("unexpected event: %s", frame.String())
	}
	return frame.String()
}

func TestLiveWorkStreamsPatches(t *testing.T) {
	st, h := testServer(t)
	r, cancel := openStream(t, h)
	defer cancel()
	first := readPatch(t, r)
	if !strings.Contains(first, `id="activity"`) || !strings.Contains(first, `id="live"`) {
		t.Fatalf("initial patch: %s", first)
	}
	const summary = "Watch added for example/repo"
	if _, err := st.AppendEvent(t.Context(), store.Event{Summary: summary}); err != nil {
		t.Fatal(err)
	}
	if frame := readPatch(t, r); !strings.Contains(frame, summary) {
		t.Fatalf("update: %s", frame)
	}
}

func TestLiveWorkUnsubscribesOnDisconnect(t *testing.T) {
	st, h := testServer(t)
	r, cancel := openStream(t, h)
	readPatch(t, r)
	if st.ChangeSubscribers() != 1 {
		t.Fatal("expected one active subscriber")
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for st.ChangeSubscribers() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("subscriber leaked on disconnect")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLiveWorkEscapesEventText(t *testing.T) {
	st, h := testServer(t)
	event := store.Event{Summary: "line one\rline two\n<script>alert(1)</script>", Kind: "example"}
	if _, err := st.AppendEvent(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	r, cancel := openStream(t, h)
	defer cancel()
	frame := readPatch(t, r)
	// Bare carriage returns also terminate SSE lines. Every line of the
	// stored summary must stay inside the patch's data fields.
	if strings.Contains(frame, "\r") || !strings.Contains(frame, "line two") ||
		!strings.Contains(frame, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("unexpected event text in patch: %q", frame)
	}
}

func TestStaticAssets(t *testing.T) {
	_, h := testServer(t)
	js := get(identified(h), "/static/datastar.js")
	if js.Code != 200 || !strings.HasPrefix(js.Body.String(), "// Datastar v1.0.5") {
		t.Error("missing Datastar 1.0.5")
	}
	css := get(identified(h), "/static/app.css")
	if css.Code != 200 || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") {
		t.Error("missing stylesheet")
	}
}
