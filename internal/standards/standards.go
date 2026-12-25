// Package standards reads whether servers meet the tasks an admin marked as
// standards (docs/api-slice-8.md, "Standards"). It is a read over runs
// mangest already keeps: nothing about results is stored.
package standards

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"mangest/internal/servers"
	"mangest/internal/tasks"
)

// StaleAfter is how old a check may be before it is stale.
const StaleAfter = 7 * 24 * time.Hour

// States of a cell.
const (
	Meets       = "meets"
	Differs     = "differs"
	Failed      = "failed"
	Unreachable = "unreachable"
	NotChecked  = "not_checked"
)

// Totals counts cells by state; Stale counts the stale ones, whatever
// their state.
type Totals struct {
	Meets       int `json:"meets"`
	Differs     int `json:"differs"`
	Failed      int `json:"failed"`
	Unreachable int `json:"unreachable"`
	NotChecked  int `json:"not_checked"`
	Stale       int `json:"stale"`
}

func (t *Totals) add(c Cell) {
	switch c.State {
	case Meets:
		t.Meets++
	case Differs:
		t.Differs++
	case Failed:
		t.Failed++
	case Unreachable:
		t.Unreachable++
	default:
		t.NotChecked++
	}
	if c.Stale {
		t.Stale++
	}
}

// Standard is one marked task. MayRun is filled in by the caller, who
// knows who is asking.
type Standard struct {
	TaskID         int64       `json:"task_id"`
	Name           string      `json:"name"`
	Summary        string      `json:"summary"`
	Version        int         `json:"version"`
	ChangesServers bool        `json:"changes_servers"`
	MayRun         bool        `json:"may_run"`
	Pins           []tasks.Pin `json:"pins"`
	ServerIDs      []int64     `json:"server_ids"`
	Totals         Totals      `json:"totals"`
}

// Server is a server at least one standard selects.
type Server struct {
	ID          int64               `json:"id"`
	Name        string              `json:"name"`
	Environment servers.Environment `json:"environment"`
	Totals      Totals              `json:"totals"`
}

// Cell is one standard on one server it selects.
type Cell struct {
	TaskID        int64         `json:"task_id"`
	ServerID      int64         `json:"server_id"`
	Evidence      *CellEvidence `json:"evidence"`
	State         string        `json:"state"`
	Changes       int           `json:"changes"`
	UntestedSteps int           `json:"untested_steps"`
	RunID         *int64        `json:"run_id"`
	CheckedAt     *time.Time    `json:"checked_at"`
	DryRun        *bool         `json:"dry_run"`
	Stale         bool          `json:"stale"`
}

// Grid is the answer of GET /standards.
type Grid struct {
	StaleAfterDays int        `json:"stale_after_days"`
	Standards      []Standard `json:"standards"`
	Servers        []Server   `json:"servers"`
	Cells          []Cell     `json:"cells"`
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Member is a project member's id and display name.
type Member struct {
	ID   int64
	Name string
}

// MemberLister lists the members of a project.
type MemberLister interface {
	Members(ctx context.Context, project int64) ([]Member, error)
}

// Config configures a standards Service.
type Config struct {
	Now            func() time.Time
	EvidenceMaxKiB int
	Members        MemberLister
}

// Service reads the standards grid, control findings, exceptions and
// framework references of a project.
type Service struct {
	db             *sql.DB
	q              querier
	now            func() time.Time
	evidenceMaxKiB int
	members        MemberLister
}

// New returns a Service reading and writing db.
func New(db *sql.DB, cfg Config) *Service {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	maxKiB := cfg.EvidenceMaxKiB
	if maxKiB <= 0 {
		maxKiB = 1024
	}
	return &Service{db: db, q: db, now: now, evidenceMaxKiB: maxKiB, members: cfg.Members}
}

// Grid reads every standard of project and every server they select, with
// one cell each, in a bounded number of queries however large the grid.
func (s *Service) Grid(ctx context.Context, project int64) (Grid, error) {
	g := Grid{StaleAfterDays: int(StaleAfter / (24 * time.Hour)), Standards: []Standard{}, Servers: []Server{}, Cells: []Cell{}}
	byTask, catalogs, err := s.standards(ctx, project, &g)
	if err != nil {
		return Grid{}, err
	}
	if len(g.Standards) == 0 {
		return g, nil
	}
	if err := s.pins(ctx, project, g.Standards, byTask); err != nil {
		return Grid{}, err
	}
	if err := s.cells(ctx, project, &g, byTask); err != nil {
		return Grid{}, err
	}
	if err := s.attachEvidence(ctx, project, &g, byTask, catalogs); err != nil {
		return Grid{}, err
	}
	return g, nil
}

func (s *Service) standards(ctx context.Context, project int64, g *Grid) (map[int64]int, map[int64]*tasks.Catalog, error) {
	rows, err := s.q.QueryContext(ctx, `SELECT t.id, t.name, t.summary, t.version, t.changes_servers, COALESCE(tv.definition_json, '')
		FROM task_standards ts
		JOIN tasks t ON t.id = ts.task_id
		LEFT JOIN task_versions tv ON tv.task_id = t.id AND tv.version = t.version
		WHERE t.project_id = ? AND t.archived_at IS NULL
		ORDER BY t.name, t.id`, project)
	if err != nil {
		return nil, nil, fmt.Errorf("read the standards of project %d: %w", project, err)
	}
	defer rows.Close()
	byTask := map[int64]int{}
	catalogs := map[int64]*tasks.Catalog{}
	for rows.Next() {
		st := Standard{Pins: []tasks.Pin{}, ServerIDs: []int64{}}
		var defJSON string
		if err := rows.Scan(&st.TaskID, &st.Name, &st.Summary, &st.Version, &st.ChangesServers, &defJSON); err != nil {
			return nil, nil, fmt.Errorf("read the standards of project %d: %w", project, err)
		}
		cat, err := decodeCatalog(defJSON)
		if err != nil {
			return nil, nil, fmt.Errorf("decode catalog of task %d: %w", st.TaskID, err)
		}
		if cat != nil {
			catalogs[st.TaskID] = cat
		}
		byTask[st.TaskID] = len(g.Standards)
		g.Standards = append(g.Standards, st)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the standards of project %d: %w", project, err)
	}
	return byTask, catalogs, nil
}

func (s *Service) pins(ctx context.Context, project int64, list []Standard, byTask map[int64]int) error {
	rows, err := s.q.QueryContext(ctx, `SELECT tp.task_id, tp.environment_id, e.name, tp.group_name
		FROM task_pins tp JOIN task_standards ts ON ts.task_id = tp.task_id
		JOIN tasks t ON t.id = tp.task_id JOIN environments e ON e.id = tp.environment_id
		WHERE t.project_id = ? ORDER BY tp.task_id, tp.position`, project)
	if err != nil {
		return fmt.Errorf("read the pins of the standards of project %d: %w", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			task int64
			p    tasks.Pin
		)
		if err := rows.Scan(&task, &p.EnvironmentID, &p.EnvironmentName, &p.GroupName); err != nil {
			return fmt.Errorf("read the pins of the standards of project %d: %w", project, err)
		}
		if i, ok := byTask[task]; ok {
			list[i].Pins = append(list[i].Pins, p)
		}
	}
	return rows.Err()
}

// cellsQuery pairs each standard with the servers its pins select, as
// tasks.Task's pinned_server_ids does, and joins the latest finished run
// of the task that targeted the server. A not_targeted result in a run
// that ended as it should, or that targeted no server, did not check it.
const cellsQuery = `WITH std AS (
	SELECT t.id, t.version FROM task_standards ts JOIN tasks t ON t.id = ts.task_id
	WHERE t.project_id = ?1 AND t.archived_at IS NULL
), pinned AS (
	SELECT DISTINCT std.id AS task_id, s.id AS server_id
	FROM std
	JOIN task_pins tp ON tp.task_id = std.id
	JOIN servers s ON s.project_id = ?1 AND s.environment_id = tp.environment_id AND s.in_inventory = 1
	JOIN server_groups sg ON sg.server_id = s.id AND sg.name = tp.group_name
), checks AS (
	SELECT r.task_id, rs.server_id, r.id AS run_id, r.status AS run_status, COALESCE(r.reason, '') AS reason,
		r.dry_run, r.task_version, r.finished_at, COALESCE(rs.status, '') AS result, rs.changed, rs.skipped,
		ROW_NUMBER() OVER (PARTITION BY r.task_id, rs.server_id ORDER BY r.id DESC) AS n
	FROM runs r JOIN run_servers rs ON rs.run_id = r.id
	WHERE r.project_id = ?1 AND r.status <> 'running'
		AND (r.task_id, rs.server_id) IN (SELECT task_id, server_id FROM pinned)
		AND NOT (rs.status IS 'not_targeted' AND (r.status = 'succeeded' OR r.reason IS 'no_servers_targeted'))
)
SELECT p.task_id, std.version, s.id, s.name, e.id, e.name, e.protected,
	c.run_id, c.run_status, c.reason, c.dry_run, c.task_version, c.finished_at, c.result, c.changed, c.skipped
FROM pinned p
JOIN std ON std.id = p.task_id
JOIN servers s ON s.id = p.server_id
JOIN environments e ON e.id = s.environment_id
LEFT JOIN checks c ON c.task_id = p.task_id AND c.server_id = p.server_id AND c.n = 1`

// check is a cell's run, as cellsQuery reads it.
type check struct {
	runID             sql.NullInt64
	runStatus, reason sql.NullString
	dryRun            sql.NullBool
	taskVersion       sql.NullInt64
	finishedAt        sql.NullString
	result            sql.NullString
	changed, skipped  sql.NullInt64
}

func (s *Service) cells(ctx context.Context, project int64, g *Grid, byTask map[int64]int) error {
	rows, err := s.q.QueryContext(ctx, cellsQuery, project)
	if err != nil {
		return fmt.Errorf("read the checks of the standards of project %d: %w", project, err)
	}
	defer rows.Close()
	now := s.now()
	srvs := map[int64]*Server{}
	var cells []Cell
	for rows.Next() {
		var (
			c       Cell
			version int
			srv     Server
			k       check
		)
		if err := rows.Scan(&c.TaskID, &version, &srv.ID, &srv.Name, &srv.Environment.ID, &srv.Environment.Name, &srv.Environment.Protected,
			&k.runID, &k.runStatus, &k.reason, &k.dryRun, &k.taskVersion, &k.finishedAt, &k.result, &k.changed, &k.skipped); err != nil {
			return fmt.Errorf("read the checks of the standards of project %d: %w", project, err)
		}
		c.ServerID = srv.ID
		if err := fill(&c, k, version, now); err != nil {
			return err
		}
		if _, ok := srvs[srv.ID]; !ok {
			srvs[srv.ID] = &srv
		}
		cells = append(cells, c)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the checks of the standards of project %d: %w", project, err)
	}

	for _, srv := range srvs {
		g.Servers = append(g.Servers, *srv)
	}
	sort.Slice(g.Servers, func(i, j int) bool {
		a, b := g.Servers[i], g.Servers[j]
		return a.Name < b.Name || a.Name == b.Name && a.ID < b.ID
	})
	place := map[int64]int{}
	for i, srv := range g.Servers {
		place[srv.ID] = i
	}
	sort.Slice(cells, func(i, j int) bool {
		a, b := cells[i], cells[j]
		if a.TaskID != b.TaskID {
			return byTask[a.TaskID] < byTask[b.TaskID]
		}
		return place[a.ServerID] < place[b.ServerID]
	})
	for _, c := range cells {
		st := &g.Standards[byTask[c.TaskID]]
		st.ServerIDs = append(st.ServerIDs, c.ServerID)
		st.Totals.add(c)
		g.Servers[place[c.ServerID]].Totals.add(c)
	}
	for i := range g.Standards {
		sort.Slice(g.Standards[i].ServerIDs, func(a, b int) bool { return g.Standards[i].ServerIDs[a] < g.Standards[i].ServerIDs[b] })
	}
	g.Cells = append(g.Cells, cells...)
	return nil
}

// fill works out c from its run k, for a task now at version
// (docs/api-slice-8.md, "State").
func fill(c *Cell, k check, version int, now time.Time) error {
	if !k.runID.Valid {
		c.State = NotChecked
		return nil
	}
	at, err := time.Parse(time.RFC3339, k.finishedAt.String)
	if err != nil {
		return fmt.Errorf("run %d: finished_at: %w", k.runID.Int64, err)
	}
	run, dry := k.runID.Int64, k.dryRun.Bool
	c.RunID, c.CheckedAt, c.DryRun = &run, &at, &dry
	c.Changes = int(k.changed.Int64)
	if dry {
		c.UntestedSteps = int(k.skipped.Int64)
	}
	c.Stale = !k.taskVersion.Valid || k.taskVersion.Int64 < int64(version) || now.Sub(at) > StaleAfter
	finished := k.runStatus.String == "succeeded" || k.runStatus.String == "failed" && k.reason.String == "server_failed"
	switch result := k.result.String; {
	case result == "unreachable":
		c.State = Unreachable
	case !finished || result != "ok" && result != "changed":
		c.State = Failed
	case result == "changed" && dry:
		c.State = Differs
	default:
		c.State = Meets
	}
	return nil
}
