package tasks

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"strings"
	"unicode"

	"mangest/internal/repos"
)

// AutoNote is the note on version 1 of a task mangest made on its own.
const AutoNote = "Made by mangest for this playbook. Edit it to give it a form and a description."

// AutoTasks makes a plain app task, version 1, for each playbook of the
// scan sc of repository repo that has no task in the project yet, archived
// ones included, so a task someone archived is not made again. A playbook
// whose plays all only import others (no hosts of their own) gets none: its
// plays are the imported playbooks'. It returns the slugs made, in the
// scan's order. The actor of the trail's events is the caller's.
func (s *Service) AutoTasks(ctx context.Context, project, repo int64, sc repos.Scan) ([]string, error) {
	made := []string{}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, p := range sc.Playbooks {
			if !runsPlays(p) {
				continue
			}
			var has bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE project_id = ? AND repository_id = ? AND playbook = ?)`,
				project, repo, p.Path).Scan(&has); err != nil {
				return fmt.Errorf("look for a task of %s: %w", p.Path, err)
			}
			if has {
				continue
			}
			name := autoName(p)
			slug, err := freeSlug(ctx, tx, project, MakeSlug(name))
			if err != nil {
				return err
			}
			def := Definition{Playbook: p.Path, Name: name, ChangesServers: true, TimeoutSeconds: DefaultTimeout, Fields: []Field{}}
			if _, err := s.insert(ctx, tx, newTask{project: project, repo: repo, slug: slug, def: def, note: AutoNote,
				origin: OriginApp, commit: sc.Commit, status: PlaybookPresent}); err != nil {
				return err
			}
			made = append(made, slug)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return made, nil
}

func runsPlays(p repos.Playbook) bool {
	for _, play := range p.Plays {
		if play.Hosts != "" {
			return true
		}
	}
	return false
}

// autoName is the first play's name, or the file's name in words when the
// play has none, holds a template, or is not one line of text.
func autoName(p repos.Playbook) string {
	for _, play := range p.Plays {
		n := strings.TrimSpace(play.Name)
		if play.Hosts == "" || n == "" || strings.ContainsAny(n, "{}") || strings.IndexFunc(n, unicode.IsControl) >= 0 {
			break
		}
		return clip(n)
	}
	base := strings.TrimSuffix(strings.TrimSuffix(path.Base(p.Path), ".yml"), ".yaml")
	words := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' {
			return ' '
		}
		return r
	}, base))
	if words == "" {
		words = "Playbook"
	}
	return clip(strings.ToUpper(words[:1]) + words[1:])
}

// clip keeps a name to the 80 characters a task's name may have.
func clip(s string) string {
	r := []rune(s)
	if len(r) > 80 {
		return strings.TrimSpace(string(r[:80]))
	}
	return s
}

// freeSlug is slug, or slug-2, slug-3 and so on, the first no task of the
// project has, archived ones included.
func freeSlug(ctx context.Context, tx *sql.Tx, project int64, slug string) (string, error) {
	if slug == "" {
		slug = "playbook"
	}
	for n := 1; ; n++ {
		candidate := slug
		if n > 1 {
			suffix := fmt.Sprintf("-%d", n)
			base := slug
			if len(base)+len(suffix) > 63 {
				base = strings.TrimRight(base[:63-len(suffix)], "-")
			}
			candidate = base + suffix
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE project_id = ? AND slug = ?)`, project, candidate).Scan(&taken); err != nil {
			return "", fmt.Errorf("find a slug for %s: %w", slug, err)
		}
		if !taken {
			return candidate, nil
		}
	}
}

// retireAutoTasks archives the tasks mangest made on its own for playbook of
// repository repo that nobody has changed (version 1, made by no person),
// once a task file gives that playbook a task: the file's task replaces
// them. A task someone edited stays.
func (s *Service) retireAutoTasks(ctx context.Context, tx *sql.Tx, project, repo int64, playbook string) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE project_id = ? AND repository_id = ? AND playbook = ?
		AND origin = ? AND created_by IS NULL AND version = 1 AND archived_at IS NULL`, project, repo, playbook, OriginApp)
	if err != nil {
		return fmt.Errorf("find the tasks made for %s: %w", playbook, err)
	}
	var list []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return fmt.Errorf("find the tasks made for %s: %w", playbook, err)
		}
		list = append(list, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("find the tasks made for %s: %w", playbook, err)
	}
	for _, t := range list {
		if err := s.setArchived(ctx, tx, t, true); err != nil {
			return err
		}
	}
	return nil
}
