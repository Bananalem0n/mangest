package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Prune deletes the output.log of every finished run that ended more than
// logsAge ago, and the artifacts folder of every one that ended more than
// artifactsAge ago. A zero age keeps those files for ever. The run's record
// stays, so history still lists it; its output then reads as empty.
//
// Files are removed through an os.Root on the run's folder, so a link a
// playbook left in place of either is removed, never followed.
//
// ponytail: one global age per kind, scanning every finished run. Add
// per-project ages or a pruned_at column when installations hold enough runs
// for the hourly scan to show.
func (s *Service) Prune(ctx context.Context, logsAge, artifactsAge time.Duration) (removed int, err error) {
	if logsAge <= 0 && artifactsAge <= 0 {
		return 0, nil
	}
	// Only runs older than the shorter age that is set can lose anything.
	shortest := max(logsAge, artifactsAge)
	if logsAge > 0 && artifactsAge > 0 {
		shortest = min(logsAge, artifactsAge)
	}
	now := s.now().UTC()
	cutoff := now.Add(-shortest).Truncate(time.Second).Format(time.RFC3339)
	rows, err := s.db.QueryContext(ctx, `SELECT id, finished_at FROM runs
		WHERE status != ? AND finished_at IS NOT NULL AND finished_at < ? ORDER BY id`, StatusRunning, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune runs: %w", err)
	}
	type ended struct {
		id int64
		at time.Time
	}
	var list []ended
	for rows.Next() {
		var e ended
		var at string
		if err := rows.Scan(&e.id, &at); err != nil {
			rows.Close()
			return 0, fmt.Errorf("prune runs: %w", err)
		}
		if e.at, err = time.Parse(time.RFC3339, at); err != nil {
			rows.Close()
			return 0, fmt.Errorf("prune runs: run %d finished_at %q: %w", e.id, at, err)
		}
		list = append(list, e)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, fmt.Errorf("prune runs: %w", err)
	}
	var errs []error
	for _, e := range list {
		if ctx.Err() != nil {
			break
		}
		age := now.Sub(e.at)
		dropLog := logsAge > 0 && age > logsAge
		dropArtifacts := artifactsAge > 0 && age > artifactsAge
		if !dropLog && !dropArtifacts {
			continue
		}
		dir, err := s.openRunDir(e.id)
		if errors.Is(err, errMissing) || errors.Is(err, errLeaves) || errors.Is(err, errNotKind) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("prune run %d: %w", e.id, err))
			continue
		}
		did := false
		if dropLog {
			switch err := dir.Remove("output.log"); {
			case err == nil:
				did = true
			case !errors.Is(err, os.ErrNotExist):
				errs = append(errs, fmt.Errorf("prune run %d output: %w", e.id, err))
			}
		}
		if dropArtifacts {
			if _, err := dir.Lstat("artifacts"); err == nil {
				if err := dir.RemoveAll("artifacts"); err != nil {
					errs = append(errs, fmt.Errorf("prune run %d artifacts: %w", e.id, err))
				} else {
					did = true
				}
			}
		}
		dir.Close()
		if did {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}
