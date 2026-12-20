package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type SubQuestion struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type Question struct {
	ID           int64         `json:"id"`
	TaskID       int64         `json:"task_id"`
	RunID        string        `json:"run_id"`
	StageID      string        `json:"stage_id"`
	PromptID     string        `json:"prompt_id"`
	Kind         string        `json:"kind"`
	Message      string        `json:"message"`
	SubQuestions []SubQuestion `json:"questions,omitempty"`
	Status       string        `json:"status"`
}

const questionCols = "id,task_id,run_id,stage_id,prompt_id,kind,message,sub_questions,status"

func scanQuestion(row scanner) (Question, error) {
	var q Question
	var sub string
	err := row.Scan(&q.ID, &q.TaskID, &q.RunID, &q.StageID, &q.PromptID, &q.Kind, &q.Message, &sub, &q.Status)
	if err == nil {
		err = json.Unmarshal([]byte(sub), &q.SubQuestions)
	}
	return q, err
}

func (s *Store) Question(ctx context.Context, id int64) (Question, error) {
	return one(s.db.QueryRowContext(ctx, "SELECT "+questionCols+" FROM questions WHERE id=?", id), scanQuestion)
}

func (s *Store) Questions(ctx context.Context, taskID int64) ([]Question, error) {
	return collect(ctx, s, scanQuestion, "SELECT "+questionCols+" FROM questions WHERE task_id=? ORDER BY id", taskID)
}

func (s *Store) OpenQuestions(ctx context.Context) ([]Question, error) {
	return collect(ctx, s, scanQuestion, "SELECT "+questionCols+" FROM questions WHERE status='open' ORDER BY id")
}

var ErrQuestionAnswered = errors.New("question already answered")

func (s *Store) RecordQuestion(ctx context.Context, q Question) error {
	sub, err := json.Marshal(q.SubQuestions)
	if err != nil {
		return err
	}
	return s.deliveryWrite(ctx, "question for task", func(tx *sql.Tx) (string, error) {
		if err := changed(tx.ExecContext(ctx, `INSERT INTO questions(task_id,run_id,stage_id,prompt_id,kind,message,sub_questions,status,resume_status)
 SELECT id,?,?,?,?,?,?,'open',status FROM tasks WHERE id=? AND status IN ('running','updating')
 AND EXISTS(SELECT 1 FROM steps WHERE task_id=tasks.id AND run_id=? AND finished_at='')
 ON CONFLICT(task_id,run_id,stage_id,prompt_id) DO NOTHING`, q.RunID, q.StageID, q.PromptID, q.Kind, q.Message, string(sub), q.TaskID, q.RunID)); err != nil {
			if errors.Is(err, ErrNotFound) {
				var answered bool
				if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM questions WHERE task_id=? AND run_id=? AND stage_id=? AND prompt_id=? AND status='answered')`, q.TaskID, q.RunID, q.StageID, q.PromptID).Scan(&answered); e != nil {
					return "", e
				}
				if answered {
					return "", ErrQuestionAnswered
				}
			}
			return "", err
		}
		return fmt.Sprint(q.TaskID), changed(tx.ExecContext(ctx, "UPDATE tasks SET status='question',updated_at=? WHERE id=?", stamp(time.Now()), q.TaskID))
	})
}

// Keep the open step and run ID. The scheduler resumes the original worker,
// including a correction round belonging to an existing PR.
func (s *Store) CompleteQuestion(ctx context.Context, id int64) error {
	return s.deliveryWrite(ctx, "answered question", func(tx *sql.Tx) (string, error) {
		if err := changed(tx.ExecContext(ctx, "UPDATE questions SET status='answered' WHERE id=? AND status='open'", id)); err != nil {
			return "", err
		}
		return fmt.Sprint(id), changed(tx.ExecContext(ctx, `UPDATE tasks SET status=(SELECT resume_status FROM questions WHERE id=?),updated_at=?
 WHERE id=(SELECT task_id FROM questions WHERE id=?) AND status='question'`, id, stamp(time.Now()), id))
	})
}

// Fail only the exact gate inspected by the scheduler. An answer or a PR
// notice can retire it while the Host lookup is in flight.
func (s *Store) FailQuestion(ctx context.Context, id int64, reason string) error {
	return s.deliveryWrite(ctx, "failed question", func(tx *sql.Tx) (string, error) {
		return fmt.Sprint(id), changed(tx.ExecContext(ctx, `UPDATE tasks SET status='error',error=?,updated_at=?
 WHERE status='question' AND id=(SELECT task_id FROM questions WHERE id=? AND status='open')`, reason, stamp(time.Now()), id))
	})
}
