// Package tags keeps the tags people put on a project's servers,
// repositories, tasks and playbooks, and what they write about a playbook.
// Both live in mangest only: nothing here reads or writes a repository.
package tags

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/audit"
)

// Kinds of things that carry tags.
const (
	KindServer     = "server"
	KindRepository = "repository"
	KindTask       = "task"
	KindPlaybook   = "playbook"
)

// Limits, from docs/api-slice-3.md, "Tags".
const (
	MaxTags        = 20
	MaxKey         = 64
	MaxValue       = 128
	MaxDescription = 2000
)

// Tag is one key and its value. The value may be empty.
type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func (t Tag) String() string {
	if t.Value == "" {
		return t.Key
	}
	return t.Key + ": " + t.Value
}

// Ref names one tagged thing. For a playbook ID is its repository's id and
// Playbook its path; for anything else Playbook is "".
type Ref struct {
	Kind     string
	ID       int64
	Playbook string
}

// Entry is one tag on one thing, as GET …/tags lists it.
type Entry struct {
	Kind     string `json:"kind"`
	ID       int64  `json:"id"`
	Playbook string `json:"playbook"`
	Key      string `json:"key"`
	Value    string `json:"value"`
}

// InvalidError is a list of tags, a filter or a description that breaks a
// rule. Field names the part, such as tags.2.key.
type InvalidError struct {
	Field   string
	Message string
}

func (e *InvalidError) Error() string { return e.Field + ": " + e.Message }

var keyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*$`)

// Check returns list sorted by key when every tag keeps the rules: a key of
// lower-case letters, digits and . _ / -, starting with a letter or digit,
// up to 64 characters and not starting with mangest; a value of up to 128
// characters with no control character and no space at either end; each
// key once; up to 20 tags.
func Check(list []Tag) ([]Tag, error) {
	if len(list) > MaxTags {
		return nil, &InvalidError{"tags", fmt.Sprintf("A thing has up to %d tags; this list has %d.", MaxTags, len(list))}
	}
	seen := map[string]bool{}
	out := make([]Tag, 0, len(list))
	for i, t := range list {
		field := fmt.Sprintf("tags.%d", i)
		if err := CheckKey(t.Key, field+".key"); err != nil {
			return nil, err
		}
		if seen[t.Key] {
			return nil, &InvalidError{field + ".key", fmt.Sprintf("The key %q is there twice. A key has one value.", t.Key)}
		}
		seen[t.Key] = true
		if err := checkValue(t.Value, field+".value"); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Key < out[b].Key })
	return out, nil
}

// CheckKey reports whether key keeps the rules for a key, naming field.
func CheckKey(key, field string) error {
	switch {
	case key == "":
		return &InvalidError{field, "A tag needs a key."}
	case utf8.RuneCountInString(key) > MaxKey:
		return &InvalidError{field, fmt.Sprintf("A key is up to %d characters.", MaxKey)}
	case !keyPattern.MatchString(key):
		return &InvalidError{field, fmt.Sprintf("The key %q may use lower-case letters, digits and . _ / -, and starts with a letter or digit.", key)}
	case strings.HasPrefix(key, "mangest"):
		return &InvalidError{field, "Keys that start with mangest are kept for mangest. Choose another key."}
	}
	return nil
}

func checkValue(v, field string) error {
	switch {
	case utf8.RuneCountInString(v) > MaxValue:
		return &InvalidError{field, fmt.Sprintf("A value is up to %d characters.", MaxValue)}
	case strings.TrimSpace(v) != v:
		return &InvalidError{field, "A value has no space at its start or end."}
	case strings.IndexFunc(v, unicode.IsControl) >= 0:
		return &InvalidError{field, "A value is one line of text, with no tab or other control character."}
	}
	return nil
}

// Filter is a tag a list is narrowed to: things with Key, and when HasValue
// is set, with that exact Value.
type Filter struct {
	Key      string
	Value    string
	HasValue bool
}

// ParseFilter reads ?tag=: "key" matches any value, "key:value" that value.
func ParseFilter(text string) (Filter, error) {
	key, value, has := strings.Cut(text, ":")
	if err := CheckKey(key, "tag"); err != nil {
		var ie *InvalidError
		if errors.As(err, &ie) {
			ie.Message += " Send tag=key, or tag=key:value."
		}
		return Filter{}, err
	}
	return Filter{Key: key, Value: value, HasValue: has}, nil
}

// Service reads and changes tags and playbook notes.
type Service struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a Service on db, which must have the schema from the store's
// migrations.
func New(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now}
}

// List returns the project's tags, ordered by kind, thing and key. An
// empty kind means every kind.
func (s *Service) List(ctx context.Context, project int64, kind string) ([]Entry, error) {
	query := `SELECT kind, ref_id, playbook, key, value FROM tags WHERE project_id = ?`
	args := []any{project}
	if kind != "" {
		query += ` AND kind = ?`
		args = append(args, kind)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY kind, ref_id, playbook, key`, args...)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Kind, &e.ID, &e.Playbook, &e.Key, &e.Value); err != nil {
			return nil, fmt.Errorf("list tags: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	return out, nil
}

// Matching returns the things of kind in the project that carry f.
func (s *Service) Matching(ctx context.Context, project int64, kind string, f Filter) (map[Ref]bool, error) {
	query := `SELECT ref_id, playbook FROM tags WHERE project_id = ? AND kind = ? AND key = ?`
	args := []any{project, kind, f.Key}
	if f.HasValue {
		query += ` AND value = ?`
		args = append(args, f.Value)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("match tags: %w", err)
	}
	defer rows.Close()
	out := map[Ref]bool{}
	for rows.Next() {
		ref := Ref{Kind: kind}
		if err := rows.Scan(&ref.ID, &ref.Playbook); err != nil {
			return nil, fmt.Errorf("match tags: %w", err)
		}
		out[ref] = true
	}
	return out, rows.Err()
}

// Of returns the tags of one thing, sorted by key.
func (s *Service) Of(ctx context.Context, project int64, ref Ref) ([]Tag, error) {
	return of(ctx, s.db, project, ref)
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func of(ctx context.Context, q querier, project int64, ref Ref) ([]Tag, error) {
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM tags
		WHERE project_id = ? AND kind = ? AND ref_id = ? AND playbook = ? ORDER BY key`, project, ref.Kind, ref.ID, ref.Playbook)
	if err != nil {
		return nil, fmt.Errorf("read tags: %w", err)
	}
	defer rows.Close()
	out := []Tag{}
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.Key, &t.Value); err != nil {
			return nil, fmt.Errorf("read tags: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Set replaces the tags of one thing and records the change in the trail
// as tags.changed, naming the thing by name. The caller checks that the
// thing is in the project. A list that changes nothing records nothing.
func (s *Service) Set(ctx context.Context, project int64, ref Ref, name string, list []Tag) ([]Tag, error) {
	list, err := Check(list)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("set tags: %w", err)
	}
	defer tx.Rollback()
	before, err := setIn(ctx, tx, project, ref, list)
	if err != nil {
		return nil, err
	}
	if text(before) != text(list) {
		ch := audit.Changes{}
		ch.Note("tags", text(before), text(list))
		if err := audit.Record(ctx, tx, audit.Event{ProjectID: project, Action: "tags.changed", SubjectType: subjectType(ref.Kind),
			SubjectID: ref.ID, SubjectName: name, Changes: ch, At: s.now()}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("set tags: %w", err)
	}
	return list, nil
}

// setIn replaces ref's tags inside tx and returns the ones it had.
func setIn(ctx context.Context, tx *sql.Tx, project int64, ref Ref, list []Tag) ([]Tag, error) {
	before, err := of(ctx, tx, project, ref)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE project_id = ? AND kind = ? AND ref_id = ? AND playbook = ?`,
		project, ref.Kind, ref.ID, ref.Playbook); err != nil {
		return nil, fmt.Errorf("set tags: %w", err)
	}
	for _, t := range list {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tags (project_id, kind, ref_id, playbook, key, value) VALUES (?, ?, ?, ?, ?, ?)`,
			project, ref.Kind, ref.ID, ref.Playbook, t.Key, t.Value); err != nil {
			return nil, fmt.Errorf("set tags: %w", err)
		}
	}
	return before, nil
}

// subjectType is the trail's word for a kind: a playbook is a file, named
// by its path, with its repository's id.
func subjectType(kind string) string {
	if kind == KindPlaybook {
		return "file"
	}
	return kind
}

// text is a list of tags as the trail records it: "team: web, canary".
func text(list []Tag) string {
	parts := make([]string, len(list))
	for i, t := range list {
		parts[i] = t.String()
	}
	return strings.Join(parts, ", ")
}
