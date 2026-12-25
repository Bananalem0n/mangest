package tasks

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"mangest/internal/repos"
)

// addHosts fills in playbook_hosts from one scan per repository. A
// checkout that cannot be scanned leaves them empty: the hosts are a hint
// on the task page, and the run checks the playbook itself.
func (s *Service) addHosts(ctx context.Context, list []Task) {
	if s.scans == nil {
		return
	}
	scans := map[int64]*repos.Scan{}
	for i := range list {
		t := &list[i]
		if t.PlaybookStatus != PlaybookPresent {
			continue
		}
		sc, ok := scans[t.RepositoryID]
		if !ok {
			got, err := s.scans.Scan(ctx, t.RepositoryID)
			if err == nil {
				sc = &got
			}
			scans[t.RepositoryID] = sc
		}
		if sc == nil {
			continue
		}
		t.PlaybookHosts = PlaybookHosts(*sc, t.Playbook)
	}
}

// PlaybookHosts is the hosts value of each play of playbook in sc, each
// once, in order.
func PlaybookHosts(sc repos.Scan, playbook string) []string {
	hosts := []string{}
	for _, p := range sc.Playbooks {
		if p.Path != playbook {
			continue
		}
		for _, play := range p.Plays {
			if play.Hosts != "" && !slices.Contains(hosts, play.Hosts) {
				hosts = append(hosts, play.Hosts)
			}
		}
	}
	return hosts
}

// PlaybookStatus is what sc says of playbook: present, unreadable, or
// missing.
func PlaybookStatus(sc repos.Scan, playbook string) string {
	if !CheckPlaybookPath(playbook) {
		return PlaybookMissing
	}
	for _, p := range sc.Playbooks {
		if p.Path == playbook {
			return PlaybookPresent
		}
	}
	for _, u := range sc.Unreadable {
		if u.Path == playbook {
			return PlaybookUnreadable
		}
	}
	return PlaybookMissing
}

// AfterSync works out again the playbook_status of every task of
// repository id, at the scan sc of its new commit.
func (s *Service) AfterSync(ctx context.Context, id int64, sc repos.Scan) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		return updateStatuses(ctx, tx, id, sc)
	})
}

func updateStatuses(ctx context.Context, tx *sql.Tx, repo int64, sc repos.Scan) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, playbook, playbook_status FROM tasks WHERE repository_id = ?`, repo)
	if err != nil {
		return fmt.Errorf("list the repository's tasks: %w", err)
	}
	type change struct {
		id     int64
		status string
	}
	var changes []change
	for rows.Next() {
		var (
			id               int64
			playbook, status string
		)
		if err := rows.Scan(&id, &playbook, &status); err != nil {
			rows.Close()
			return fmt.Errorf("list the repository's tasks: %w", err)
		}
		if now := PlaybookStatus(sc, playbook); now != status {
			changes = append(changes, change{id, now})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list the repository's tasks: %w", err)
	}
	for _, c := range changes {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET playbook_status = ? WHERE id = ?`, c.status, c.id); err != nil {
			return fmt.Errorf("update the playbook status of task %d: %w", c.id, err)
		}
	}
	return nil
}
