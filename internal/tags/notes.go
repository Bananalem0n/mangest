package tags

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/audit"
)

// Note is what people wrote about one playbook: a description and tags.
// The playbook file is not touched.
type Note struct {
	RepositoryID    int64      `json:"repository_id"`
	Playbook        string     `json:"playbook"`
	Description     string     `json:"description"`
	Tags            []Tag      `json:"tags"`
	UpdatedByUserID *int64     `json:"updated_by_user_id"`
	UpdatedBy       string     `json:"updated_by"`
	UpdatedAt       *time.Time `json:"updated_at"`
}

// CheckDescription reports whether d keeps the rules: up to 2000
// characters, with no control character but a line break.
func CheckDescription(d string) error {
	if utf8.RuneCountInString(d) > MaxDescription {
		return &InvalidError{"description", fmt.Sprintf("A description is up to %d characters.", MaxDescription)}
	}
	if strings.IndexFunc(d, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 {
		return &InvalidError{"description", "A description is text and line breaks, with no tab or other control character."}
	}
	return nil
}

// Notes returns every playbook of the repository that has a description or
// tags, ordered by path.
func (s *Service) Notes(ctx context.Context, project, repository int64) ([]Note, error) {
	byPath := map[string]*Note{}
	var order []string
	get := func(p string) *Note {
		if n := byPath[p]; n != nil {
			return n
		}
		n := &Note{RepositoryID: repository, Playbook: p, Tags: []Tag{}}
		byPath[p] = n
		order = append(order, p)
		return n
	}
	rows, err := s.db.QueryContext(ctx, `SELECT n.playbook, n.description, n.updated_by, coalesce(u.display_name, ''), n.updated_at
		FROM playbook_notes n JOIN repositories r ON r.id = n.repository_id LEFT JOIN users u ON u.id = n.updated_by
		WHERE n.repository_id = ? AND r.project_id = ?`, repository, project)
	if err != nil {
		return nil, fmt.Errorf("read playbook notes: %w", err)
	}
	for rows.Next() {
		var p, desc, by, at string
		var byID sql.NullInt64
		if err := rows.Scan(&p, &desc, &byID, &by, &at); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read playbook notes: %w", err)
		}
		n := get(p)
		n.Description, n.UpdatedBy = desc, by
		if byID.Valid {
			id := byID.Int64
			n.UpdatedByUserID = &id
		}
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			n.UpdatedAt = &t
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read playbook notes: %w", err)
	}
	list, err := s.db.QueryContext(ctx, `SELECT playbook, key, value FROM tags
		WHERE project_id = ? AND kind = 'playbook' AND ref_id = ? ORDER BY playbook, key`, project, repository)
	if err != nil {
		return nil, fmt.Errorf("read playbook tags: %w", err)
	}
	for list.Next() {
		var p string
		var t Tag
		if err := list.Scan(&p, &t.Key, &t.Value); err != nil {
			list.Close()
			return nil, fmt.Errorf("read playbook tags: %w", err)
		}
		n := get(p)
		n.Tags = append(n.Tags, t)
	}
	list.Close()
	if err := list.Err(); err != nil {
		return nil, fmt.Errorf("read playbook tags: %w", err)
	}
	out := make([]Note, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	sortNotes(out)
	return out, nil
}

func sortNotes(list []Note) {
	sort.Slice(list, func(a, b int) bool { return list[a].Playbook < list[b].Playbook })
}

// SetNote replaces what people wrote about one playbook of the repository,
// and records playbook_note.changed in the trail. The caller checks that
// the repository is in the project and the playbook in its scan. An empty
// description with no tags removes the note.
func (s *Service) SetNote(ctx context.Context, project, repository int64, playbook, description string, list []Tag, by int64) (Note, error) {
	if err := CheckDescription(description); err != nil {
		return Note{}, err
	}
	list, err := Check(list)
	if err != nil {
		return Note{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Note{}, fmt.Errorf("set playbook note: %w", err)
	}
	defer tx.Rollback()
	var before string
	err = tx.QueryRowContext(ctx, `SELECT description FROM playbook_notes WHERE repository_id = ? AND playbook = ?`, repository, playbook).Scan(&before)
	if err != nil && err != sql.ErrNoRows {
		return Note{}, fmt.Errorf("set playbook note: %w", err)
	}
	now := s.now().UTC().Truncate(time.Second)
	var byID any
	if by != 0 {
		byID = by
	}
	if description == "" {
		_, err = tx.ExecContext(ctx, `DELETE FROM playbook_notes WHERE repository_id = ? AND playbook = ?`, repository, playbook)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO playbook_notes (repository_id, playbook, description, updated_by, updated_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (repository_id, playbook) DO UPDATE SET description = excluded.description, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
			repository, playbook, description, byID, now.Format(time.RFC3339))
	}
	if err != nil {
		return Note{}, fmt.Errorf("set playbook note: %w", err)
	}
	oldTags, err := setIn(ctx, tx, project, Ref{Kind: KindPlaybook, ID: repository, Playbook: playbook}, list)
	if err != nil {
		return Note{}, err
	}
	ch := audit.Changes{}
	ch.Note("description", before, description)
	ch.Note("tags", text(oldTags), text(list))
	if len(ch) > 0 {
		if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "playbook_note.changed", SubjectType: subjectType(KindPlaybook),
			SubjectID: repository, SubjectName: playbook, Changes: ch, At: now}); err != nil {
			return Note{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Note{}, fmt.Errorf("set playbook note: %w", err)
	}
	notes, err := s.Notes(ctx, project, repository)
	if err != nil {
		return Note{}, err
	}
	for _, n := range notes {
		if n.Playbook == playbook {
			return n, nil
		}
	}
	return Note{RepositoryID: repository, Playbook: playbook, Tags: []Tag{}}, nil
}
