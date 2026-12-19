package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/tsauth"
	"github.com/bketelsen/frosty/internal/webhook"
)

func TestWebhookHandlerRoutesOnlyAllowedPosts(t *testing.T) {
	cfg := config.Webhook{AllowedNodes: []string{"proxy"}, AllowedTags: []string{"tag:proxy"}}
	who := peers{
		"node":  {Node: "proxy"},
		"tag":   {Tags: []string{"tag:proxy"}},
		"other": {Node: "other"},
	}
	h := newWebhookHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := tsauth.FromContext(r.Context()); !ok {
			t.Error("receiver reached without an authenticated identity")
		}
		w.WriteHeader(http.StatusAccepted)
	}), who, cfg, slog.Default())

	for _, tc := range []struct {
		method, path, remote string
		want                 int
	}{
		{"POST", "/github/webhook", "node", http.StatusAccepted},
		{"POST", "/github/webhook", "tag", http.StatusAccepted},
		{"POST", "/github/webhook", "other", http.StatusForbidden},
		{"GET", "/github/webhook", "node", http.StatusNotFound},
		{"POST", "/", "node", http.StatusNotFound},
		{"POST", "/github/webhook/", "node", http.StatusNotFound},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.RemoteAddr = tc.remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s from %s = %d, want %d", tc.method, tc.path, tc.remote, w.Code, tc.want)
		}
	}
}

func TestInstallationSyncCoalescesOnlyInstallationNotices(t *testing.T) {
	requests := make(installationSync, 1)
	requests.HandleNotice(t.Context(), webhook.Notice{Event: "push"})
	if len(requests) != 0 {
		t.Fatal("push queued a sync")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		requests.HandleNotice(ctx, webhook.Notice{Event: "installation"})
		requests.HandleNotice(ctx, webhook.Notice{Event: "installation_repositories"})
	}()
	select {
	case <-done:
		if len(requests) != 1 {
			t.Fatalf("got %d queued syncs, want 1", len(requests))
		}
	case <-ctx.Done():
		t.Fatal("an installation notice blocked on a queued sync")
	}
}
