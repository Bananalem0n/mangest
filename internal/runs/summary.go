package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mangest/internal/ansible"
)

// summaryFile, in a run's folder, holds Ansible's end-of-run summary for
// the chosen servers once Ansible has printed it whole: the position in the
// run of each server it named, with its counts, and no text of the output.
// A mangest that restarts before it recorded how the run ended reads it, so
// a server the summary named keeps its result and only the others are
// stopped (docs/api-slice-2.md, "Runs"). output.log cannot always stand in
// for it: the inventory's secret values are hidden there, and a value can
// be any text, such as "failed" or a server's name.
const summaryFile = "summary.json"

// maxSummaryFile bounds what is read of summaryFile: one short entry per
// chosen server.
const maxSummaryFile = 1 << 20

type summaryEntry struct {
	Position int            `json:"position"`
	Counts   ansible.Counts `json:"counts"`
}

// saveSummary writes summaryFile in dir for the servers named, in position
// order, that hosts, the summary as Ansible printed it, names. The file is
// replaced whole, so a restart reads the last one written or none.
func saveSummary(dir string, names []string, hosts map[string]ansible.Counts) error {
	entries := []summaryEntry{}
	for i, name := range names {
		if c, ok := hosts[name]; ok {
			entries = append(entries, summaryEntry{Position: i, Counts: c})
		}
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("save the summary: %w", err)
	}
	f, err := os.CreateTemp(dir, ".summary-*")
	if err != nil {
		return fmt.Errorf("save the summary: %w", err)
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, summaryFile))
	}
	if err != nil {
		return errors.Join(fmt.Errorf("save the summary: %w", err), os.Remove(f.Name()))
	}
	return nil
}

// summaryAfterRestart returns the counts, by position, of the servers of a
// run left running that Ansible's summary named. It reads summaryFile, and
// output.log when there is none: Ansible was cut off while it printed the
// summary, or an older mangest started the run. What cannot be read names
// no server.
func (s *Service) summaryAfterRestart(ctx context.Context, run Run) map[int]ansible.Counts {
	dir, err := s.openRunDir(run.ID)
	if err != nil {
		return nil
	}
	defer dir.Close()
	if named, ok := readSummary(dir, len(run.ServerIDs)); ok {
		return named
	}
	names, err := s.serverNames(ctx, run.ID)
	if err != nil {
		return nil
	}
	f, info, err := openNoFollow(dir, "output.log", false)
	if err != nil {
		return nil
	}
	defer f.Close()
	var recap ansible.Recap
	// What was read before an error still counts: the lines are whole.
	_ = readLines(io.LimitReader(f, info.Size()), recap.Line)
	hosts, _ := recap.Hosts()
	named := map[int]ansible.Counts{}
	for i, name := range names {
		if c, ok := hosts[name]; ok {
			named[i] = c
		}
	}
	return named
}

// readSummary reads summaryFile in dir, for a run of n servers. It is false
// when there is no such file or it is not one saveSummary wrote.
func readSummary(dir *os.Root, n int) (map[int]ansible.Counts, bool) {
	f, _, err := openNoFollow(dir, summaryFile, false)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSummaryFile+1))
	if err != nil || len(b) > maxSummaryFile {
		return nil, false
	}
	var entries []summaryEntry
	if err := json.Unmarshal(b, &entries); err != nil || entries == nil {
		return nil, false
	}
	named := make(map[int]ansible.Counts, len(entries))
	for _, e := range entries {
		if _, seen := named[e.Position]; seen || e.Position < 0 || e.Position >= n {
			return nil, false
		}
		named[e.Position] = e.Counts
	}
	return named, true
}

// serverNames returns the names of a run's chosen servers, in position
// order, as they were when it started.
func (s *Service) serverNames(ctx context.Context, id int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_name FROM run_servers WHERE run_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, fmt.Errorf("read run %d's servers: %w", id, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read run %d's servers: %w", id, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read run %d's servers: %w", id, err)
	}
	return names, nil
}
