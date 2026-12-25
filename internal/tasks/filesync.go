package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"mangest/internal/audit"
	"mangest/internal/repos"
)

// UnreadableFile is a task file that could not be read.
type UnreadableFile struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// SkippedFile is a file in the task folder that gave no task.
type SkippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// FileChanges is what reading a repository's task files changed: a sync's
// task_changes.
type FileChanges struct {
	Added      []string         `json:"added"`
	Updated    []string         `json:"updated"`
	Archived   []string         `json:"archived"`
	Unreadable []UnreadableFile `json:"unreadable"`
	Skipped    []SkippedFile    `json:"skipped"`
}

// NoFileChanges is the task_changes of a repository with task files off.
func NoFileChanges() FileChanges {
	return FileChanges{Added: []string{}, Updated: []string{}, Archived: []string{},
		Unreadable: []UnreadableFile{}, Skipped: []SkippedFile{}}
}

func (c *FileChanges) sort() {
	sort.Strings(c.Added)
	sort.Strings(c.Updated)
	sort.Strings(c.Archived)
	sort.Slice(c.Unreadable, func(i, j int) bool { return c.Unreadable[i].Path < c.Unreadable[j].Path })
	sort.Slice(c.Skipped, func(i, j int) bool { return c.Skipped[i].Path < c.Skipped[j].Path })
}

// fileTasks are the file tasks of repository repo, archived ones too, by
// their file's path.
func fileTasks(ctx context.Context, tx *sql.Tx, repo int64) (map[string]Task, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE repository_id = ? AND origin = 'file'`, repo)
	if err != nil {
		return nil, fmt.Errorf("list the repository's file tasks: %w", err)
	}
	var list []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("list the repository's file tasks: %w", err)
		}
		list = append(list, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the repository's file tasks: %w", err)
	}
	if err := fill(ctx, tx, list); err != nil {
		return nil, err
	}
	out := map[string]Task{}
	for _, t := range list {
		out[t.SourcePath] = t
	}
	return out, nil
}

// SyncFiles makes the file tasks of repository repo, in project, match
// files, the entries of its task folder read at commit, as
// docs/api-slice-3.md, "What a read changes", says. sc is the scan of the
// same commit. ctx carries mangest as the actor.
func (s *Service) SyncFiles(ctx context.Context, project, repo int64, commit string, sc repos.Scan, files []repos.TreeFile) (FileChanges, error) {
	out := NoFileChanges()
	type read struct {
		file repos.TreeFile
		slug string
		def  Definition
		err  string
	}
	var reads []read
	for _, f := range files {
		slug, ok := SlugOfFile(f.Path)
		switch {
		case !ok:
			out.Skipped = append(out.Skipped, SkippedFile{Path: f.Path,
				Reason: "Its name is not a task file's: a task file is named <slug>.yml, the slug of lower-case letters, digits and -."})
			continue
		case !f.Regular:
			reads = append(reads, read{file: f, slug: slug, err: "It is not a plain file, such as a link, so mangest does not read it."})
			continue
		case f.Content == nil:
			reads = append(reads, read{file: f, slug: slug, err: fmt.Sprintf("The file is %d bytes; a task file may be at most %d.", f.Size, MaxFileSize)})
			continue
		}
		d, err := ReadFile(f.Content)
		var fe *FileError
		if errors.As(err, &fe) {
			reads = append(reads, read{file: f, slug: slug, err: fe.Message})
			continue
		}
		if err != nil {
			return FileChanges{}, err
		}
		reads = append(reads, read{file: f, slug: slug, def: d})
	}

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		existing, err := fileTasks(ctx, tx, repo)
		if err != nil {
			return err
		}
		present := map[string]bool{}
		for _, r := range reads {
			present[r.file.Path] = true
			t, known := existing[r.file.Path]
			if r.err != "" {
				out.Unreadable = append(out.Unreadable, UnreadableFile{Path: r.file.Path, Error: r.err})
				if known && t.SourceError != r.err {
					if err := s.setSourceError(ctx, tx, t, r.err); err != nil {
						return err
					}
				}
				continue
			}
			status := PlaybookStatus(sc, r.def.Playbook)
			if !known {
				var other struct {
					origin, path string
				}
				err := tx.QueryRowContext(ctx, `SELECT origin, source_path FROM tasks WHERE project_id = ? AND slug = ?`,
					project, r.slug).Scan(&other.origin, &other.path)
				if err == nil {
					reason := fmt.Sprintf("The project already has a task with the slug %s, made in mangest. Rename the file to give this task another slug.", r.slug)
					if other.origin == OriginFile {
						reason = fmt.Sprintf("The project already has a task with the slug %s, read from %s of another repository. Rename one of the files.", r.slug, other.path)
					}
					out.Skipped = append(out.Skipped, SkippedFile{Path: r.file.Path, Reason: reason})
					continue
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("look up slug %s: %w", r.slug, err)
				}
				if _, err := s.insert(ctx, tx, newTask{project: project, repo: repo, slug: r.slug, def: r.def,
					origin: OriginFile, sourcePath: r.file.Path, commit: commit, status: status}); err != nil {
					return err
				}
				if err := s.retireAutoTasks(ctx, tx, project, repo, r.def.Playbook); err != nil {
					return err
				}
				out.Added = append(out.Added, r.slug)
				continue
			}
			came := t.ArchivedAt != nil
			if came {
				if err := s.setArchived(ctx, tx, t, false); err != nil {
					return err
				}
				out.Added = append(out.Added, t.Slug)
			}
			changed, err := s.saveDefinition(ctx, tx, t, r.def, "", commit, status, "task.updated", nil, false)
			if err != nil {
				return err
			}
			if changed && !came {
				out.Updated = append(out.Updated, t.Slug)
			}
			if !changed && status != t.PlaybookStatus {
				if _, err := tx.ExecContext(ctx, `UPDATE tasks SET playbook_status = ? WHERE id = ?`, status, t.ID); err != nil {
					return fmt.Errorf("update the playbook status of task %d: %w", t.ID, err)
				}
			}
			if t.SourceError != "" {
				if err := s.setSourceError(ctx, tx, t, ""); err != nil {
					return err
				}
			}
		}
		for p, t := range existing {
			if present[p] || t.ArchivedAt != nil {
				continue
			}
			if err := s.setArchived(ctx, tx, t, true); err != nil {
				return err
			}
			out.Archived = append(out.Archived, t.Slug)
		}
		return nil
	})
	if err != nil {
		return FileChanges{}, err
	}
	out.sort()
	return out, nil
}

// ArchiveFileTasks archives every file task of repository repo that is not
// archived yet: task files were switched off.
func (s *Service) ArchiveFileTasks(ctx context.Context, repo int64) (FileChanges, error) {
	out := NoFileChanges()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		existing, err := fileTasks(ctx, tx, repo)
		if err != nil {
			return err
		}
		for _, t := range existing {
			if t.ArchivedAt != nil {
				continue
			}
			if err := s.setArchived(ctx, tx, t, true); err != nil {
				return err
			}
			out.Archived = append(out.Archived, t.Slug)
		}
		return nil
	})
	if err != nil {
		return FileChanges{}, err
	}
	out.sort()
	return out, nil
}

func (s *Service) setSourceError(ctx context.Context, tx *sql.Tx, t Task, msg string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET source_error = ? WHERE id = ?`, msg, t.ID); err != nil {
		return fmt.Errorf("record the read of task %d: %w", t.ID, err)
	}
	return audit.Record(ctx, tx, audit.Event{ProjectID: t.ProjectID, Action: "task.unreadable", SubjectType: "task",
		SubjectID: t.ID, SubjectName: t.Name, Changes: audit.Changes{"source_error": {t.SourceError, msg}}})
}
