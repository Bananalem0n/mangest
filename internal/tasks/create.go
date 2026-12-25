package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"mangest/internal/repos"
)

// Input is a new task.
type Input struct {
	RepositoryID int64
	// Slug is "" to make one from the name.
	Slug       string
	Definition Definition
	Note       string
}

// MakeSlug makes a slug from a name as a project's is made.
func MakeSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(name) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(c)
			continue
		}
		dash = true
	}
	slug := b.String()
	if len(slug) > 63 {
		slug = strings.TrimRight(slug[:63], "-")
	}
	return slug
}

// checkInput validates the parts of a new task that need no record.
func checkInput(in Input, slugSent bool) (Input, *FieldError) {
	d, ferr := in.Definition.Check()
	if ferr != nil {
		return in, ferr
	}
	in.Definition = d
	if !slugSent {
		in.Slug = MakeSlug(d.Name)
		if in.Slug == "" {
			return in, fieldError("slug", "The name has no letter or digit to make a slug from. Send a slug.")
		}
	} else if !slugPattern.MatchString(in.Slug) {
		return in, fieldError("slug", "slug must be 1 to 63 lower-case letters, digits and -, starting with a letter or digit.")
	}
	note, ferr := cleanText("note", in.Note, MaxNote, false)
	if ferr != nil {
		return in, ferr
	}
	in.Note = note
	return in, nil
}

// scanFor scans the repository a task's playbook is in, which must belong
// to project.
func (s *Service) scanFor(ctx context.Context, project, repo int64) (repos.Scan, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM repositories WHERE project_id = ? AND id = ?`, project, repo).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return repos.Scan{}, ErrRepositoryNotFound
	}
	if err != nil {
		return repos.Scan{}, fmt.Errorf("look up repository %d: %w", repo, err)
	}
	if s.scans == nil {
		return repos.Scan{}, errors.New("tasks: no scanner configured")
	}
	return s.scans.Scan(ctx, repo)
}

// Create checks in and records the task at version 1, with the event
// task.created. slugSent is false to make the slug from the name.
// Errors: *FieldError, ErrRepositoryNotFound, *PlaybookNotFoundError,
// *SlugTakenError.
func (s *Service) Create(ctx context.Context, project int64, in Input, slugSent bool) (Task, error) {
	in, ferr := checkInput(in, slugSent)
	if ferr != nil {
		return Task{}, ferr
	}
	sc, err := s.scanFor(ctx, project, in.RepositoryID)
	if err != nil {
		return Task{}, err
	}
	if PlaybookStatus(sc, in.Definition.Playbook) != PlaybookPresent {
		return Task{}, &PlaybookNotFoundError{Playbook: in.Definition.Playbook, Commit: sc.Commit}
	}
	if err := s.validateFieldCredentials(ctx, project, in.Definition.Fields); err != nil {
		return Task{}, err
	}
	var id int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.insert(ctx, tx, newTask{project: project, repo: in.RepositoryID, slug: in.Slug, def: in.Definition,
			note: in.Note, origin: OriginApp, status: PlaybookPresent})
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, id)
}

// newTask is a task to insert at version 1.
type newTask struct {
	project, repo int64
	slug          string
	def           Definition
	note          string
	origin        string
	sourcePath    string
	commit        string
	status        string
	// event is the action recorded, task.created unless set.
	event string
}
