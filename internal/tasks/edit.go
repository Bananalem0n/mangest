package tasks

import (
	"context"
	"database/sql"
	"fmt"

	"mangest/internal/audit"
	"mangest/internal/repos"
)

// Change is an edit of a task: nil fields stay as they are.
type Change struct {
	BaseVersion    int
	Playbook       *string
	Name           *string
	Summary        *string
	Guidance       *string
	ChangesServers *bool
	TimeoutSeconds *int
	Fields         *[]Field
	Note           string
}

// Edit applies ch to an app task, as its next version, when the task is
// still at ch.BaseVersion. Errors: ErrNotFound, ErrFromFile, ErrArchived,
// *ChangedError, *FieldError, *PlaybookNotFoundError.
func (s *Service) Edit(ctx context.Context, project, id int64, ch Change) (Task, error) {
	t, err := get(ctx, s.db, project, id)
	if err != nil {
		return Task{}, err
	}
	if err := editable(t); err != nil {
		return Task{}, err
	}
	d := t.Definition()
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&d.Playbook, ch.Playbook)
	set(&d.Name, ch.Name)
	set(&d.Summary, ch.Summary)
	set(&d.Guidance, ch.Guidance)
	if ch.ChangesServers != nil {
		d.ChangesServers = *ch.ChangesServers
	}
	if ch.TimeoutSeconds != nil {
		d.TimeoutSeconds = *ch.TimeoutSeconds
	}
	if ch.Fields != nil {
		d.Fields = *ch.Fields
	}
	d, ferr := d.Check()
	if ferr != nil {
		return Task{}, ferr
	}
	if err := s.validateFieldCredentials(ctx, project, d.Fields); err != nil {
		return Task{}, err
	}
	note, ferr := cleanText("note", ch.Note, MaxNote, false)
	if ferr != nil {
		return Task{}, ferr
	}
	status := t.PlaybookStatus
	if d.Playbook != t.Playbook {
		sc, err := s.scanFor(ctx, project, t.RepositoryID)
		if err != nil {
			return Task{}, err
		}
		if PlaybookStatus(sc, d.Playbook) != PlaybookPresent {
			return Task{}, &PlaybookNotFoundError{Playbook: d.Playbook, Commit: sc.Commit}
		}
		status = PlaybookPresent
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if err := editable(cur); err != nil {
			return err
		}
		if cur.Version != ch.BaseVersion {
			return &ChangedError{Version: cur.Version}
		}
		_, err = s.saveDefinition(ctx, tx, cur, d, note, "", status, "task.updated", nil, false)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, id)
}

func editable(t Task) error {
	if t.Origin == OriginFile {
		return ErrFromFile
	}
	if t.ArchivedAt != nil {
		return ErrArchived
	}
	return nil
}

// Restore writes a new version of an app task whose definition is version
// v's. base is nil when the caller sent none. Errors: ErrNotFound,
// ErrVersionNotFound, ErrFromFile, ErrArchived, *ChangedError.
func (s *Service) Restore(ctx context.Context, project, id int64, v int, base *int) (Task, error) {
	t, err := get(ctx, s.db, project, id)
	if err != nil {
		return Task{}, err
	}
	old, err := s.version(ctx, s.db, id, v)
	if err != nil {
		return Task{}, err
	}
	if err := editable(t); err != nil {
		return Task{}, err
	}
	if err := s.validateFieldCredentials(ctx, project, old.Definition.Fields); err != nil {
		return Task{}, err
	}
	var sc *repos.Scan
	if old.Definition.Playbook != t.Playbook && s.scans != nil {
		if got, err := s.scans.Scan(ctx, t.RepositoryID); err == nil {
			sc = &got
		}
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if err := editable(cur); err != nil {
			return err
		}
		if base != nil && cur.Version != *base {
			return &ChangedError{Version: cur.Version}
		}
		status := cur.PlaybookStatus
		if old.Definition.Playbook != cur.Playbook {
			status = PlaybookMissing
			if sc != nil {
				status = PlaybookStatus(*sc, old.Definition.Playbook)
			}
		}
		_, err = s.saveDefinition(ctx, tx, cur, old.Definition, fmt.Sprintf("Restored version %d", v), "", status,
			"task.restored", audit.Changes{"restored_from": {nil, v}}, true)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, id)
}

// SetArchived archives or brings back an app task. Doing what is already
// done changes nothing. Errors: ErrNotFound, ErrFromFile.
func (s *Service) SetArchived(ctx context.Context, project, id int64, archived bool) (Task, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		t, err := get(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if t.Origin == OriginFile {
			return ErrFromFile
		}
		if (t.ArchivedAt != nil) == archived {
			return nil
		}
		return s.setArchived(ctx, tx, t, archived)
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, id)
}

func (s *Service) setArchived(ctx context.Context, tx *sql.Tx, t Task, archived bool) error {
	var at any
	action := "task.unarchived"
	if archived {
		at, action = s.nowText(), "task.archived"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET archived_at = ? WHERE id = ?`, at, t.ID); err != nil {
		return fmt.Errorf("archive task %d: %w", t.ID, err)
	}
	return audit.Record(ctx, tx, audit.Event{ProjectID: t.ProjectID, Action: action, SubjectType: "task",
		SubjectID: t.ID, SubjectName: t.Name})
}
