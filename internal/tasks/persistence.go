package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"mangest/internal/audit"
)

func (s *Service) nowText() string {
	return s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
}

// actorID is the acting person's account, or nil when mangest acts.
func actorID(ctx context.Context) any {
	if a := audit.ActorOf(ctx); a.UserID != 0 {
		return a.UserID
	}
	return nil
}

type savedByKey struct{}

// WithSavedBy names person as the one who saves the task versions written
// with ctx, while the trail's actor stays the one ctx carries: a task file
// is read by mangest, but the person whose sync read it saves the version
// (D12, docs/api-slice-7.md, "Who saved the version").
func WithSavedBy(ctx context.Context, person int64) context.Context {
	return context.WithValue(ctx, savedByKey{}, person)
}

// savedBy is who saves a version written with ctx: the person WithSavedBy
// named, or else the actor.
func savedBy(ctx context.Context) any {
	if id, ok := ctx.Value(savedByKey{}).(int64); ok && id != 0 {
		return id
	}
	return actorID(ctx)
}

func (s *Service) insert(ctx context.Context, tx *sql.Tx, n newTask) (int64, error) {
	now := s.nowText()
	who := actorID(ctx)
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks (project_id, repository_id, playbook, slug, name, summary, guidance,
		changes_servers, timeout_seconds, playbook_status, run_access, created_by, created_at, updated_by, updated_at,
		origin, version, source_path)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'operators', ?, ?, ?, ?, ?, 1, ?)`,
		n.project, n.repo, n.def.Playbook, n.slug, n.def.Name, n.def.Summary, n.def.Guidance,
		n.def.ChangesServers, n.def.TimeoutSeconds, n.status, who, now, savedBy(ctx), now, n.origin, n.sourcePath)
	if isUnique(err) {
		return 0, &SlugTakenError{Slug: n.slug}
	}
	if err != nil {
		return 0, fmt.Errorf("record task: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("record task: %w", err)
	}
	if err := s.writeVersion(ctx, tx, id, 1, n.def, n.note, n.commit, now); err != nil {
		return 0, err
	}
	event := n.event
	if event == "" {
		event = "task.created"
	}
	return id, audit.Record(ctx, tx, audit.Event{ProjectID: n.project, Action: event, SubjectType: "task",
		SubjectID: id, SubjectName: n.def.Name, Changes: audit.Changes{"version": {nil, 1}}})
}

// writeVersion replaces the task's form and writes version v of d. The
// caller has set the task's own columns, or does so in the same tx.
func (s *Service) writeVersion(ctx context.Context, tx *sql.Tx, id int64, v int, d Definition, note, commit, now string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_fields WHERE task_id = ?`, id); err != nil {
		return fmt.Errorf("replace the form of task %d: %w", id, err)
	}
	for i, f := range d.Fields {
		choices := f.Choices
		if choices == nil {
			choices = []any{}
		}
		var credID any
		if f.CredentialID != nil && *f.CredentialID > 0 {
			credID = *f.CredentialID
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_fields (task_id, position, variable, label, kind, default_json,
			choices_json, help, required, credential_kind, credential_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, i, f.Variable, f.Label, f.Kind, encodeJSON(f.Default), encodeJSON(choices), f.Help, f.Required, f.CredentialKind, credID); err != nil {
			return fmt.Errorf("record the form of task %d: %w", id, err)
		}
	}
	def, err := d.encode()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_versions (task_id, version, definition_json, note, source_commit, saved_by, saved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, v, def, note, commit, savedBy(ctx), now); err != nil {
		return fmt.Errorf("record version %d of task %d: %w", v, id, err)
	}
	return nil
}

// saveDefinition writes d as the task's next version in tx, updates its
// own columns, and records action with the changes. It returns false when
// d equals the task's definition and nothing was written, unless always.
func (s *Service) saveDefinition(ctx context.Context, tx *sql.Tx, t Task, d Definition, note, commit, status, action string,
	extra audit.Changes, always bool) (bool, error) {
	changes, err := changesBetween(t.Definition(), d)
	if err != nil {
		return false, err
	}
	if len(changes) == 0 && !always {
		return false, nil
	}
	now := s.nowText()
	next := t.Version + 1
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET playbook = ?, name = ?, summary = ?, guidance = ?, changes_servers = ?,
		timeout_seconds = ?, playbook_status = ?, version = ?, updated_by = ?, updated_at = ? WHERE id = ?`,
		d.Playbook, d.Name, d.Summary, d.Guidance, d.ChangesServers, d.TimeoutSeconds, status, next,
		savedBy(ctx), now, t.ID); err != nil {
		return false, fmt.Errorf("update task %d: %w", t.ID, err)
	}
	if err := s.writeVersion(ctx, tx, t.ID, next, d, note, commit, now); err != nil {
		return false, err
	}
	ev := audit.Changes{}
	for k, v := range changes {
		ev[k] = [2]any{v[0], v[1]}
	}
	for k, v := range extra {
		ev[k] = v
	}
	ev["version"] = [2]any{t.Version, next}
	return true, audit.Record(ctx, tx, audit.Event{ProjectID: t.ProjectID, Action: action, SubjectType: "task",
		SubjectID: t.ID, SubjectName: d.Name, Changes: ev})
}

func (s *Service) inTx(ctx context.Context, f func(*sql.Tx) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	if err := f(tx); err != nil {
		if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			return errors.Join(err, rerr)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func isUnique(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && (se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY)
}
