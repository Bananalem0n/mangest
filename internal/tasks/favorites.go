package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrFavoritesChanged means a reorder did not name exactly the person's
// visible favorites, so their list changed since they last read it.
var ErrFavoritesChanged = errors.New("tasks: the ids are not the person's favorites")

// Favorite is one task in a person's own list (docs/api-workspace.md).
type Favorite struct {
	TaskID         int64  `json:"task_id"`
	Name           string `json:"name"`
	ChangesServers bool   `json:"changes_servers"`
	Position       int    `json:"position"`
}

// Favorites returns person's favorites in project that are not archived,
// in their order. Archived ones stay stored and come back when unarchived.
func (s *Service) Favorites(ctx context.Context, project, person int64) ([]Favorite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.task_id, t.name, t.changes_servers, f.position
		FROM task_favorites f JOIN tasks t ON t.project_id = f.project_id AND t.id = f.task_id
		WHERE f.person_id = ? AND f.project_id = ? AND t.archived_at IS NULL ORDER BY f.position`, person, project)
	if err != nil {
		return nil, fmt.Errorf("list favorites: %w", err)
	}
	defer rows.Close()
	list := []Favorite{}
	for rows.Next() {
		var f Favorite
		if err := rows.Scan(&f.TaskID, &f.Name, &f.ChangesServers, &f.Position); err != nil {
			return nil, fmt.Errorf("list favorites: %w", err)
		}
		list = append(list, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list favorites: %w", err)
	}
	return list, nil
}

// SetFavorites replaces person's visible favorites in project with ids, in
// that order. Each id must be a task of project that is not archived, or
// it is ErrNotFound. Hidden (archived) favorites are kept, after the
// visible ones in their old order, so they come back when unarchived.
func (s *Service) SetFavorites(ctx context.Context, project, person int64, ids []int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE project_id = ? AND id = ? AND archived_at IS NULL`,
				project, id).Scan(&n); err != nil {
				return fmt.Errorf("check favorite %d: %w", id, err)
			}
			if n == 0 {
				return ErrNotFound
			}
		}
		created := map[int64]string{}
		var hidden []int64
		rows, err := tx.QueryContext(ctx, `SELECT f.task_id, f.created_at, t.archived_at IS NOT NULL
			FROM task_favorites f JOIN tasks t ON t.project_id = f.project_id AND t.id = f.task_id
			WHERE f.person_id = ? AND f.project_id = ? ORDER BY f.position`, person, project)
		if err != nil {
			return fmt.Errorf("read favorites: %w", err)
		}
		for rows.Next() {
			var (
				id    int64
				at    string
				isHid bool
			)
			if err := rows.Scan(&id, &at, &isHid); err != nil {
				rows.Close()
				return fmt.Errorf("read favorites: %w", err)
			}
			created[id] = at
			if isHid {
				hidden = append(hidden, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read favorites: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_favorites WHERE person_id = ? AND project_id = ?`, person, project); err != nil {
			return fmt.Errorf("clear favorites: %w", err)
		}
		now := s.nowText()
		for i, id := range append(append([]int64{}, ids...), hidden...) {
			at, ok := created[id]
			if !ok {
				at = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_favorites (person_id, project_id, task_id, position, created_at)
				VALUES (?, ?, ?, ?, ?)`, person, project, id, i, at); err != nil {
				return fmt.Errorf("save favorite %d: %w", id, err)
			}
		}
		return nil
	})
}

// ReorderFavorites puts person's visible favorites in project in the order
// of ids, which must be exactly those favorites, each once; otherwise it is
// ErrFavoritesChanged and nothing is saved. Hidden (archived) favorites keep
// their slots among the others, so they come back where they were.
func (s *Service) ReorderFavorites(ctx context.Context, project, person int64, ids []int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT f.task_id, f.position, t.archived_at IS NOT NULL
			FROM task_favorites f JOIN tasks t ON t.project_id = f.project_id AND t.id = f.task_id
			WHERE f.person_id = ? AND f.project_id = ? ORDER BY f.position`, person, project)
		if err != nil {
			return fmt.Errorf("read favorites: %w", err)
		}
		type row struct {
			id     int64
			hidden bool
		}
		var (
			all     []row
			maxPos  int
			visible = map[int64]bool{}
		)
		for rows.Next() {
			var (
				r   row
				pos int
			)
			if err := rows.Scan(&r.id, &pos, &r.hidden); err != nil {
				rows.Close()
				return fmt.Errorf("read favorites: %w", err)
			}
			all = append(all, r)
			maxPos = max(maxPos, pos)
			if !r.hidden {
				visible[r.id] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read favorites: %w", err)
		}
		if len(ids) != len(visible) {
			return ErrFavoritesChanged
		}
		for _, id := range ids {
			if !visible[id] {
				return ErrFavoritesChanged
			}
			delete(visible, id) // a second copy of id now fails the check above
		}
		order := make([]int64, 0, len(all))
		next := 0
		for _, r := range all {
			if r.hidden {
				order = append(order, r.id)
			} else {
				order = append(order, ids[next])
				next++
			}
		}
		// Two passes: UNIQUE (person, project, position) forbids a swap in place.
		for _, shift := range []int{maxPos + 1, 0} {
			for i, id := range order {
				if _, err := tx.ExecContext(ctx, `UPDATE task_favorites SET position = ?
					WHERE person_id = ? AND project_id = ? AND task_id = ?`, shift+i, person, project, id); err != nil {
					return fmt.Errorf("order favorite %d: %w", id, err)
				}
			}
		}
		return nil
	})
}
