package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

var testSecret = []byte("example-webhook-secret")

func testSignature(secret []byte, body string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(mac, body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	const body = "example payload"
	valid := testSignature(testSecret, body)
	for _, tt := range []struct {
		name, payload, signature string
		wantValid                bool
	}{
		{"valid", body, valid, true},
		{"changed body", body + "!", valid, false},
		{"wrong secret", body, testSignature([]byte("another-secret"), body), false},
		{"missing", body, "", false},
		{"wrong prefix", body, "sha1=" + strings.TrimPrefix(valid, "sha256="), false},
		{"non hex", body, "sha256=" + strings.Repeat("z", 64), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := VerifySignature(testSecret, []byte(tt.payload), tt.signature); (err == nil) != tt.wantValid {
				t.Fatalf("VerifySignature validity = %t, want %t", err == nil, tt.wantValid)
			}
		})
	}
}

func TestParseNotice(t *testing.T) {
	const repo = `"repository":{"full_name":"Example/Repo"}`
	for _, tt := range []struct {
		event, body string
		want        Notice
	}{
		{"pull_request", `"action":"synchronize","number":12,"pull_request":{"head":{"sha":"abc123"}}`, Notice{Action: "synchronize", Number: 12, HeadSHA: "abc123"}},
		{"pull_request_review", `"action":"submitted","pull_request":{"number":12,"head":{"sha":"abc123"}}`, Notice{Action: "submitted", Number: 12, HeadSHA: "abc123"}},
		{"push", `"ref":"refs/heads/main","after":"abc123"`, Notice{Ref: "refs/heads/main", HeadSHA: "abc123"}},
		{"check_run", `"check_run":{"head_sha":"abc123"}`, Notice{HeadSHA: "abc123"}},
		{"check_suite", `"check_suite":{"head_sha":"abc123"}`, Notice{HeadSHA: "abc123"}},
		{"workflow_run", `"workflow_run":{"head_sha":"abc123"}`, Notice{HeadSHA: "abc123"}},
		{"issues", `"issue":{"number":12}`, Notice{Number: 12}},
		{"installation", `"action":"created"`, Notice{Action: "created"}},
		{"status", `"sha":"abc123"`, Notice{HeadSHA: "abc123"}},
	} {
		t.Run(tt.event, func(t *testing.T) {
			body := tt.body + `,"installation":{"id":9}`
			want := tt.want
			if tt.event != "installation" {
				body += "," + repo
				want.Repo = "example/repo"
			}
			want.AppID, want.Event, want.DeliveryID, want.InstallationID = 7, tt.event, "delivery-1", 9
			got, err := ParseNotice(7, tt.event, "delivery-1", []byte("{"+body+"}"))
			if err != nil || got != want {
				t.Fatalf("ParseNotice = %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

const pullRequest = `{"action":"synchronize","number":12,"repository":{"full_name":"Example/Repo"},"pull_request":{"head":{"sha":"abc123"}}}`

func receiverRequest(receiver Receiver, app, event, id, body, signature string) int {
	req := httptest.NewRequest(http.MethodPost, "/github/webhook", strings.NewReader(body))
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", app)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-Hub-Signature-256", signature)
	resp := httptest.NewRecorder()
	receiver.ServeHTTP(resp, req)
	return resp.Code
}

func newTestReceiver(path string) Receiver {
	return Receiver{Secrets: map[int64][]byte{7: testSecret}, Socket: path}
}

func TestReceiverRejectsUnknownApp(t *testing.T) {
	path := testSocket(t)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	receiver := newTestReceiver(path)
	if got := receiverRequest(receiver, "8", "pull_request", "delivery-1", pullRequest, testSignature(testSecret, pullRequest)); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got)
	}
	if err := ln.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err == nil {
		conn.Close()
		t.Fatal("unknown App was forwarded")
	}
	if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatalf("Accept error = %v, want deadline exceeded", err)
	}
}

func TestReceiverRejectsBadSignature(t *testing.T) {
	receiver := newTestReceiver(testSocket(t))
	if got := receiverRequest(receiver, "7", "pull_request", "delivery-1", pullRequest, testSignature(testSecret, "altered body")); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got)
	}
}

func TestReceiverRejectsMissingSignatureBeforeParsing(t *testing.T) {
	receiver := newTestReceiver(testSocket(t))
	if got := receiverRequest(receiver, "7", "pull_request", "delivery-1", "invalid JSON", ""); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 before parsing", got)
	}
}

func TestReceiverRejectsLargeBody(t *testing.T) {
	receiver := newTestReceiver(testSocket(t))
	receiver.MaxBody = 1024
	body := strings.Repeat("a", 1025)
	for _, tc := range []struct{ name, signature string }{
		{"signed", testSignature(testSecret, body)},
		{"unsigned", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := receiverRequest(receiver, "7", "pull_request", "delivery-1", body, tc.signature); got != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413", got)
			}
		})
	}
}

func TestReceiverReturns502WhenServeDown(t *testing.T) {
	receiver := newTestReceiver(testSocket(t))
	start := time.Now()
	if got := receiverRequest(receiver, "7", "pull_request", "delivery-1", pullRequest, testSignature(testSecret, pullRequest)); got != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", got)
	}
	if time.Since(start) >= 4*time.Second {
		t.Fatal("forwarding failure took at least four seconds")
	}
}

func TestReceiverRejectsUnknownAppBeforeReadingBody(t *testing.T) {
	receiver := newTestReceiver(testSocket(t))
	body := &watchBody{}
	req := httptest.NewRequest(http.MethodPost, "/github/webhook", body)
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "8")
	req.Header.Set("X-Hub-Signature-256", testSignature(testSecret, pullRequest))
	resp := httptest.NewRecorder()
	receiver.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized || body.read {
		t.Fatalf("status = %d, read = %t, want 401 without reading", resp.Code, body.read)
	}
}

type watchBody struct{ read bool }

func (b *watchBody) Read([]byte) (int, error) {
	b.read = true
	return 0, io.EOF
}

func TestReceiverPingAndLineLimit(t *testing.T) {
	receiver := newTestReceiver(testSocket(t))
	if got := receiverRequest(receiver, "7", "ping", "delivery-1", "{}", testSignature(testSecret, "{}")); got != http.StatusAccepted {
		t.Fatalf("ping status = %d, want 202 without a listener", got)
	}
	body := `{"ref":"refs/heads/` + strings.Repeat("a", 5000) + `"}`
	if got := receiverRequest(receiver, "7", "push", "delivery-2", body, testSignature(testSecret, body)); got != http.StatusBadRequest {
		t.Fatalf("oversized notice status = %d, want 400", got)
	}
}

func TestReceiverRedactsSecrets(t *testing.T) {
	var output strings.Builder
	receiver := newTestReceiver(testSocket(t))
	receiver.Log = slog.New(slog.NewTextHandler(&output, nil))
	body := `{"ref":"refs/heads/not-for-the-log","secret":"private-payload-value"}`
	sig := testSignature(testSecret, body)
	if got := receiverRequest(receiver, "7", "push", "delivery-1", body, sig); got != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", got)
	}
	if got := output.String(); !strings.Contains(got, "delivery_id=delivery-1") ||
		strings.Contains(got, "not-for-the-log") || strings.Contains(got, "private-payload-value") ||
		strings.Contains(got, sig) || strings.Contains(got, receiver.Socket) {
		t.Fatal("forwarding failure log did not contain only safe delivery information")
	}
	if got := fmt.Sprintf("%+v %#v %s %x", receiver, &receiver, receiver, &receiver); got != strings.TrimSpace(strings.Repeat("[redacted] ", 4)) {
		t.Error("receiver formatting did not redact all fields")
	}
}

func TestReceiverToListenerEndToEnd(t *testing.T) {
	path, st, received := startTestListener(t)
	receiver := newTestReceiver(path)
	send := func(id string) {
		t.Helper()
		if got := receiverRequest(receiver, "7", "pull_request", id, pullRequest, testSignature(testSecret, pullRequest)); got != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", got)
		}
	}
	send("delivery-1")
	if n := waitNotice(t, received); n.Repo != "example/repo" || n.Number != 12 || n.HeadSHA != "abc123" {
		t.Fatalf("unexpected notice: %+v", n)
	}
	events, err := st.RecentEvents(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "github.pull_request" ||
		events[0].Summary != "pull_request synchronize on example/repo#12" {
		t.Fatalf("unexpected events: %+v", events)
	}
	send("delivery-1")
	if got := receiverRequest(receiver, "7", "push", "barrier", "{}", testSignature(testSecret, "{}")); got != http.StatusAccepted {
		t.Fatalf("barrier status = %d, want 202", got)
	}
	if n := waitNotice(t, received); n.DeliveryID != "barrier" {
		t.Fatalf("duplicate notice reached handler: %+v", n)
	}
	events, err = st.RecentEvents(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Kind != "github.push" || events[1].Kind != "github.pull_request" {
		t.Fatalf("unexpected events after duplicate: %+v", events)
	}
}

func TestListenerRejectsOversizeAndInvalid(t *testing.T) {
	path, st, received := startTestListener(t)
	for _, line := range []string{
		`{"app_id":7,"event":"push","delivery_id":"oversize","ref":"` + strings.Repeat("x", 5000) + `"}`,
		`{"app_id":7,"event":"push","delivery_id":"invalid","repo":"../etc"}`,
		`{"app_id":7,"event":"push","delivery_id":"valid","repo":"example/repo","action":"private-payload-value"}`,
	} {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprintln(conn, line)
		conn.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := waitNotice(t, received); n.DeliveryID != "valid" {
		t.Fatalf("invalid notice reached handler: %+v", n)
	}
	events, err := st.RecentEvents(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "github.push" || events[0].Summary != "push on example/repo" {
		t.Fatalf("events = %+v, want one github.push without arbitrary action text", events)
	}
}

func TestListenerPreservesExistingNonSocketAndActiveSocket(t *testing.T) {
	for _, kind := range []string{"file", "symlink", "live socket"} {
		t.Run(kind, func(t *testing.T) {
			path := testSocket(t)
			switch kind {
			case "file":
				if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
			case "live socket":
				ln, err := net.Listen("unix", path)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := (&Listener{Path: path}).Serve(ctx); err == nil {
				t.Fatal("listener did not reject the existing path")
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("listener replaced or removed the existing path")
			}
		})
	}
}

func TestListenerRestartsAfterStaleSocketAndStopsWithOpenClient(t *testing.T) {
	path := testSocket(t)
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, cancel := startTestListenerAt(t, path)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cancel()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket after shutdown: %v", err)
	}
}

func testSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "events.sock")
}

type testNoticeHandler chan Notice

func (h testNoticeHandler) HandleNotice(_ context.Context, n Notice) { h <- n }

func startTestListener(t *testing.T) (string, *store.Store, <-chan Notice) {
	t.Helper()
	path := testSocket(t)
	st, received, _ := startTestListenerAt(t, path)
	return path, st, received
}

func startTestListenerAt(t *testing.T, path string) (*store.Store, <-chan Notice, func()) {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	received := make(testNoticeHandler, 10)
	done := make(chan error, 1)
	go func() { done <- (&Listener{Path: path, Store: st, Handler: received}).Serve(ctx) }()
	stop := func() {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("listener did not stop")
		}
	}
	stop = sync.OnceFunc(stop)
	t.Cleanup(stop)
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); {
		if info, err := os.Lstat(path); err == nil && info.Mode().Perm() == 0660 {
			return st, received, stop
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("listener did not become ready")
	return nil, nil, nil
}

func waitNotice(t *testing.T, received <-chan Notice) Notice {
	t.Helper()
	select {
	case n := <-received:
		return n
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for notice")
		return Notice{}
	}
}
