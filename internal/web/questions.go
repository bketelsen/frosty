package web

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type questionPage struct {
	pageLayout
	Question store.Question
	Summary  string
}

func (questionPage) Title() string { return "Stage question" }

func (p questionPage) DocTitle() string {
	return fmt.Sprintf("Question %d for task #%d", p.Question.ID, p.Question.TaskID)
}

func questionSummary(q store.Question) string {
	return fmt.Sprintf("Send this answer to %s for task %d, question %d", q.StageID, q.TaskID, q.ID)
}

func (s *Server) question(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	q, err := s.st.Question(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	owner, _ := tsauth.FromContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	page := questionPage{pageLayout{owner, s.github != nil, false}, q, questionSummary(q)}
	if err = s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render stage question")
	}
}
