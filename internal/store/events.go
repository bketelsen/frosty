package store

import (
	"context"
	"encoding/json"
	"time"
)

type Event struct {
	ID                     int64
	At                     time.Time
	Kind, Subject, Summary string
	Data                   json.RawMessage
}

func (s *Store) AppendEvent(ctx context.Context, e Event) (Event, error) {
	e.At = time.Now().UTC()
	var data any
	if e.Data != nil {
		data = string(e.Data)
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO events(at, kind, subject, summary, data)
 VALUES (?, ?, ?, ?, ?)`, e.At.Format(time.RFC3339Nano), e.Kind, e.Subject, e.Summary, data)
	if err != nil {
		return Event{}, err
	}
	s.notify()
	e.ID, err = result.LastInsertId()
	return e, err
}

func (s *Store) RecentEvents(ctx context.Context, limit int) ([]Event, error) {
	// Append order is stable even when timestamps coincide.
	rows, err := s.db.QueryContext(ctx, `SELECT id, at, kind, subject, summary, data
 FROM events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var e Event
		var at string
		var data []byte
		if err := rows.Scan(&e.ID, &at, &e.Kind, &e.Subject, &e.Summary, &data); err != nil {
			return nil, err
		}
		e.At, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		e.Data = data
		events = append(events, e)
	}
	return events, rows.Err()
}
