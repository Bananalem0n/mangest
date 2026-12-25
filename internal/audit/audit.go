// Package audit keeps the trail of changes (docs/api-slice-2.md, section
// Changes): one event per change to the set-up, written in the same
// transaction as the change, so a change that fails leaves no event and an
// event is never lost from a change that was made.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Actor is who made a change.
type Actor struct {
	// UserID is 0 when mangest acted by itself.
	UserID int64
	// Name is the person's display name when the change was made. The
	// trail keeps it, so renaming the person later does not rewrite
	// history.
	Name string
}

// Mangest is the actor of work no person asked for, such as reading an
// inventory file again after a sync.
var Mangest = Actor{Name: "mangest"}

type actorKey struct{}

type causeKey struct{}

// WithActor returns ctx carrying a as the actor of the changes made with it.
//
// When a is mangest and ctx carries a person, that person is kept as the
// cause of what mangest then writes for them, such as the servers of a
// followed file read again after their sync (docs/api-execution.md, 23).
// The trail still names mangest; only target_changes names the cause.
func WithActor(ctx context.Context, a Actor) context.Context {
	if a.UserID == 0 {
		if c, _ := ctx.Value(causeKey{}).(Actor); c.UserID == 0 {
			if prev := ActorOf(ctx); prev.UserID != 0 {
				ctx = context.WithValue(ctx, causeKey{}, prev)
			}
		}
	} else {
		// A person acts: any earlier cause is not theirs to carry.
		ctx = context.WithValue(ctx, causeKey{}, Actor{})
	}
	return context.WithValue(ctx, actorKey{}, a)
}

// CauseOf returns the person whose call made the changes made with ctx: the
// actor when a person, otherwise the person mangest acts for, otherwise
// Mangest (no person: mangest on its own).
func CauseOf(ctx context.Context) Actor {
	if a := ActorOf(ctx); a.UserID != 0 {
		return a
	}
	if c, ok := ctx.Value(causeKey{}).(Actor); ok && c.UserID != 0 {
		return c
	}
	return Mangest
}

// ActorOf returns the actor ctx carries, or Mangest when it carries none.
// The API puts the acting person in every request's context, so only work
// mangest starts by itself reaches this without one.
func ActorOf(ctx context.Context) Actor {
	if a, ok := ctx.Value(actorKey{}).(Actor); ok {
		return a
	}
	return Mangest
}

// Changes maps a field to its value before and after the change. It never
// holds a key path's contents, a password or a token.
type Changes map[string][2]any

// Note records field when before and after differ. They must be
// comparable values: text, numbers, true or false, or nil.
func (c Changes) Note(field string, before, after any) {
	if before != after {
		c[field] = [2]any{before, after}
	}
}

// Event is one change to record.
type Event struct {
	// ProjectID is 0 for a change that belongs to no project, such as one
	// to a user or a shared group.
	ProjectID   int64
	Action      string
	SubjectType string
	SubjectID   int64
	SubjectName string
	// Changes is nil or empty when the action says it all.
	Changes Changes
	// At is zero for now.
	At time.Time
}

// Record writes e in tx, the transaction that makes the change, as done by
// the actor ctx carries.
func Record(ctx context.Context, tx *sql.Tx, e Event) error {
	if e.Action == "" || e.SubjectType == "" {
		return errors.New("audit: an event needs an action and a subject type")
	}
	changes := e.Changes
	if changes == nil {
		changes = Changes{}
	}
	changesJSON, err := json.Marshal(changes)
	if err != nil {
		return fmt.Errorf("audit: encode the changes of %s: %w", e.Action, err)
	}
	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	actor := ActorOf(ctx)
	var project, actorID any
	if e.ProjectID != 0 {
		project = e.ProjectID
	}
	if actor.UserID != 0 {
		actorID = actor.UserID
	}
	stamp := at.UTC().Truncate(time.Second).Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `INSERT INTO audit_events
		(at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		stamp, project, actorID, actor.Name,
		e.Action, e.SubjectType, e.SubjectID, e.SubjectName, string(changesJSON))
	if err != nil {
		return fmt.Errorf("audit: record %s: %w", e.Action, err)
	}
	if e.ProjectID == 0 || !TargetChange(e) {
		return nil
	}
	// Every change to the set-up comes through here in its own
	// transaction, so recording target changes here reaches every writer:
	// a person's edit, and what mangest writes for one.
	eventID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("audit: read the id of %s: %w", e.Action, err)
	}
	cause, via := CauseOf(ctx), "mangest"
	if actor.UserID != 0 {
		via = "person"
	}
	var causeID any
	if cause.UserID != 0 {
		causeID = cause.UserID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO target_changes
		(project_id, at, changed_by, changed_by_name, via, action, subject_type, subject_id, audit_event_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ProjectID, stamp, causeID, cause.Name, via, e.Action, e.SubjectType, e.SubjectID, eventID); err != nil {
		return fmt.Errorf("audit: record the target change of %s: %w", e.Action, err)
	}
	return nil
}

// TargetChange reports whether e changes what a bound schedule runs on: a
// server's settings, groups, inventory or confirmed host key, a followed
// file's settings, or a credential's value (docs/api-execution.md, 23). A
// host key seen to differ is not: that is the server's own doing, and the
// person who confirms the new key is the one recorded. Neither is a
// credential renamed, which binds nothing.
func TargetChange(e Event) bool {
	switch e.SubjectType {
	case "server":
		switch e.Action {
		case "server.added", "server.updated", "server.removed", "server.left_inventory",
			"server.host_key_trusted", "server.host_key_invalidated":
			return true
		}
	case "inventory_source":
		switch e.Action {
		case "inventory_source.followed", "inventory_source.updated", "inventory_source.unfollowed":
			return true
		}
	case "credential":
		switch e.Action {
		case "credential.deleted":
			return true
		case "credential.updated":
			_, rotated := e.Changes["rotated"]
			return rotated
		}
	}
	return false
}

// Limits of List, from docs/api-slice-2.md, section Changes.
const (
	DefaultLimit = 50
	MaxLimit     = 500
)

// Entry is a recorded event, as GET …/events answers it.
type Entry struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	Actor       string    `json:"actor"`
	ActorUserID *int64    `json:"actor_user_id"`
	Action      string    `json:"action"`
	SubjectType string    `json:"subject_type"`
	SubjectID   int64     `json:"subject_id"`
	SubjectName string    `json:"subject_name"`
	// Changes is the stored object as it was written.
	Changes json.RawMessage `json:"changes"`
}

// Service reads the trail.
type Service struct {
	db *sql.DB
}

// New returns a Service reading db, which must have the schema from the
// store's migrations.
func New(db *sql.DB) *Service {
	return &Service{db: db}
}

// List returns a project's events, newest first. limit is 0 for
// DefaultLimit.
func (s *Service) List(ctx context.Context, project int64, limit int) ([]Entry, error) {
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaxLimit {
		return nil, fmt.Errorf("audit: limit %d is outside 1 to %d", limit, MaxLimit)
	}
	// Ids only grow, so the newest event has the highest id, even when two
	// happened in the same second.
	rows, err := s.db.QueryContext(ctx, `SELECT id, at, actor_user_id, actor_name, action, subject_type,
		subject_id, subject_name, changes_json
		FROM audit_events WHERE project_id = ? ORDER BY id DESC LIMIT ?`, project, limit)
	if err != nil {
		return nil, fmt.Errorf("audit: list events: %w", err)
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var (
			e       Entry
			at      string
			actorID sql.NullInt64
			changes string
		)
		if err := rows.Scan(&e.ID, &at, &actorID, &e.Actor, &e.Action, &e.SubjectType,
			&e.SubjectID, &e.SubjectName, &changes); err != nil {
			return nil, fmt.Errorf("audit: read event: %w", err)
		}
		if e.At, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("audit: event %d: at: %w", e.ID, err)
		}
		if actorID.Valid {
			e.ActorUserID = &actorID.Int64
		}
		if !json.Valid([]byte(changes)) {
			return nil, fmt.Errorf("audit: event %d: changes are not JSON", e.ID)
		}
		e.Changes = json.RawMessage(changes)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit: list events: %w", err)
	}
	return out, nil
}
