package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

// WithRefresh sets the function Check now calls. cmd/frosty passes the memory
// collector's Refresh, the same function the webhook handler uses.
func (s *Server) WithRefresh(refresh func(context.Context, string) (store.Snapshot, error)) {
	s.refresh = refresh
}

// Each snapshot action appears only where its existing path is available.
func (s *Server) canCheck() bool  { return s.github != nil && s.refresh != nil }
func (s *Server) canReview() bool { return s.github != nil && s.reader != nil }

// /reruns/request is registered only with passkeys configured.
func (s *Server) canRerun() bool { return s.keys != nil && s.github != nil && s.reader != nil }

// watchItem is a snapshot item with the actions the page offers for it.
type watchItem struct {
	store.SnapshotItem
	Repo      string
	Number    int
	RunID     int64
	PRPath    string // set when Frosty tracks the PR
	CanReview bool
	CanRerun  bool
}

// parseRef reads "<prefix>owner/repo#<n>" and validates every part.
func parseRef(ref, prefix string) (repo string, n int64, ok bool) {
	rest, found := strings.CutPrefix(ref, prefix)
	if !found {
		return "", 0, false
	}
	repo, num, found := strings.Cut(rest, "#")
	if !found {
		return "", 0, false
	}
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return "", 0, false
	}
	n, err = strconv.ParseInt(num, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != num {
		return "", 0, false
	}
	return repo, n, true
}

func (s *Server) watchItem(ctx context.Context, watchRepo string, item store.SnapshotItem, page memoryPage) watchItem {
	out := watchItem{SnapshotItem: item}
	switch item.Kind {
	case "pull_request":
		repo, n, ok := parseRef(item.Ref, "pr:")
		if !ok || !strings.EqualFold(repo, watchRepo) || n > 1<<31-1 {
			return out
		}
		out.Repo, out.Number = repo, int(n)
		// The lookup the /prs/{owner}/{repo}/{n} handler uses to answer 404.
		_, tracked, err := s.st.PRByNumber(ctx, repo, out.Number)
		switch {
		case err != nil:
		case tracked:
			out.PRPath = "/prs/" + url.PathEscape(repo[:strings.Index(repo, "/")]) + "/" + url.PathEscape(repo[strings.Index(repo, "/")+1:]) + "/" + strconv.Itoa(out.Number)
		default:
			out.CanReview = page.CanReview
		}
	case "run":
		repo, id, ok := parseRef(item.Ref, "run:")
		if ok && strings.EqualFold(repo, watchRepo) && item.Conclusion == "failure" {
			out.Repo, out.RunID, out.CanRerun = repo, id, page.CanRerun
		}
	}
	return out
}

func (s *Server) checkWatch(w http.ResponseWriter, r *http.Request) {
	var in struct{ Repo string }
	if !readJSON(w, r, &in) {
		return
	}
	if _, err := ghread.ValidRepo(in.Repo); err != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	if _, err := s.refresh(r.Context(), in.Repo); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, redact.Scrub(err.Error()), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) requestItemReview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repo   string
		Number int
		Focus  string
	}
	if !readJSON(w, r, &in) {
		return
	}
	id, err := delivery.RequestPRReview(r.Context(), s.st, s.reader, in.Repo, in.Number, in.Focus)
	if err != nil {
		http.Error(w, redact.Scrub(err.Error()), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"id": id, "path": "/pr-reviews/" + strconv.FormatInt(id, 10)}); err != nil {
		s.log.Error("send review id")
	}
}
