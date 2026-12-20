package web

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
)

func (s *Server) WithReader(reader ghread.Reader) { s.reader = reader }

func rerunSummary(r store.Rerun) string {
	summary := fmt.Sprintf("Rerun failed jobs for %s run %d, attempt %d at %.7s", r.Repo, r.RunID, r.Attempt, r.HeadSHA)
	if r.Workflow != "" || r.Event != "" {
		summary += fmt.Sprintf(" · %s (%s)", r.Workflow, r.Event)
	}
	return summary
}

func (s *Server) requestRerun(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repo, Reason string
		RunID        int64 `json:"run_id,string"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if _, err := delivery.RequestRerun(r.Context(), s.st, s.reader, in.Repo, in.RunID, in.Reason, approver(r, "").Login); err != nil {
		decisionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) dismissRerun(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if err = s.human.DismissRerun(r.Context(), id, approver(r, "")); err != nil {
		decisionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
