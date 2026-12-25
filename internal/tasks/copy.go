package tasks

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Copy makes a new app task, version 1, of a task's definition. slug and
// name are "" to make them from the task's. Errors: ErrNotFound,
// *FieldError, *SlugTakenError.
func (s *Service) Copy(ctx context.Context, project, id int64, slug, name string) (Task, error) {
	t, err := get(ctx, s.db, project, id)
	if err != nil {
		return Task{}, err
	}
	d := t.Definition()
	if name != "" {
		d.Name = name
	}
	d, ferr := d.Check()
	if ferr != nil {
		return Task{}, ferr
	}
	if err := s.validateFieldCredentials(ctx, project, d.Fields); err != nil {
		return Task{}, err
	}
	if slug != "" && !slugPattern.MatchString(slug) {
		return Task{}, fieldError("slug", "slug must be 1 to 63 lower-case letters, digits and -, starting with a letter or digit.")
	}
	note := fmt.Sprintf("Copied from %s version %d", t.Slug, t.Version)
	var newID int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		candidate := slug
		if candidate == "" {
			if candidate, err = freeCopySlug(ctx, tx, project, t.Slug); err != nil {
				return err
			}
		}
		newID, err = s.insert(ctx, tx, newTask{project: project, repo: t.RepositoryID, slug: candidate, def: d,
			note: note, origin: OriginApp, status: t.PlaybookStatus})
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Get(ctx, project, newID)
}

// freeCopySlug is slug-copy, or slug-copy-2, -3 and so on, the first that
// no task of project has, cut to fit 63 characters.
func freeCopySlug(ctx context.Context, tx *sql.Tx, project int64, slug string) (string, error) {
	for n := 1; ; n++ {
		suffix := "-copy"
		if n > 1 {
			suffix = fmt.Sprintf("-copy-%d", n)
		}
		base := slug
		if len(base)+len(suffix) > 63 {
			base = strings.TrimRight(base[:63-len(suffix)], "-")
		}
		candidate := base + suffix
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE project_id = ? AND slug = ?)`,
			project, candidate).Scan(&taken); err != nil {
			return "", fmt.Errorf("find a slug for the copy: %w", err)
		}
		if !taken {
			return candidate, nil
		}
	}
}
