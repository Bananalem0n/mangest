package approvals

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"mangest/internal/revisions"
)

func newClaim() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// holdLaunchIn takes launch holds with claim on app's snapshots, in tx.
func (s *Service) holdLaunchIn(ctx context.Context, tx *sql.Tx, app Approval, claim string) error {
	for _, id := range []int64{app.snapshotID, app.inventorySnapshotID} {
		if id == 0 {
			continue
		}
		if err := revisions.HoldIn(ctx, tx, id, revisions.HoldLaunch, claim, s.now()); err != nil {
			return err
		}
	}
	return nil
}

// Launch is a claim to start one run of an approved revision.
type Launch struct {
	Approval Approval
	Claim    string
	// Role is the run's revision_role: approved or candidate.
	Role string
	// ScheduleID is the schedule a start is of, 0 for a one-off run.
	ScheduleID int64
	// Recheck, when set, checks again at the last guard that the person
	// the run runs as may still run it (Owner 2B). Handoff calls it inside
	// its write transaction, so no change of rights commits between the
	// check and the handoff. It reads through the database, not the
	// transaction, and must not write.
	Recheck func(ctx context.Context) error
}

// ClaimScheduleStart is the claim of one start of schedule id under its
// revision in force (docs/api-execution.md, 6.2 step 4), in one write
// transaction: the schedule is enabled and not held, its revision in force
// is still inForce, that approval is approved, its snapshots ready, and
// the live rows still bind what it approved. A launch hold is taken. A
// *revisions.DriftError leaves the caller to hold the schedule.
func (s *Service) ClaimScheduleStart(ctx context.Context, project, id, inForce int64) (Launch, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Launch{}, fmt.Errorf("approvals: begin claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := scheduleLiveIn(ctx, tx, project, id, inForce); err != nil {
		return Launch{}, err
	}
	app, err := scanApproval(tx.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, project, inForce))
	if err != nil {
		return Launch{}, err
	}
	if app.Status != StatusApproved {
		return Launch{}, &NotPendingError{Status: app.Status}
	}
	if err := s.checkBoundIn(ctx, tx, app); err != nil {
		return Launch{}, err
	}
	role, err := scheduleRoleIn(ctx, tx, id, app)
	if err != nil {
		return Launch{}, err
	}
	l := Launch{Approval: app, Claim: newClaim(), Role: role, ScheduleID: id}
	if err := s.holdLaunchIn(ctx, tx, app, l.Claim); err != nil {
		return Launch{}, err
	}
	if err := tx.Commit(); err != nil {
		return Launch{}, fmt.Errorf("approvals: commit claim: %w", err)
	}
	return l, nil
}

// ErrScheduleChanged means the schedule was paused, held, changed or its
// revision cleared since its start was claimed.
var ErrScheduleChanged = errors.New("approvals: the schedule was paused or changed")

func scheduleLiveIn(ctx context.Context, q revisions.Querier, project, id, inForce int64) error {
	var enabled int
	var hold string
	var cur sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT enabled, hold_reason, in_force_approval_id FROM task_schedules WHERE project_id = ? AND id = ?`,
		project, id).Scan(&enabled, &hold, &cur)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrScheduleChanged
	}
	if err != nil {
		return fmt.Errorf("approvals: read schedule %d: %w", id, err)
	}
	if enabled == 0 || hold != "" || !cur.Valid || cur.Int64 != inForce {
		return ErrScheduleChanged
	}
	return nil
}

// Handoff is the last guard of a bound run (docs/api-execution.md, 6.4):
// one write transaction just before Ansible's process starts. It requires
// the approval to be approved and not revoked; for a schedule, the
// schedule enabled, not held and still running this approval; the live
// binding unchanged; the run-as person's rights (l.Recheck); and the launch
// hold in place. It then records the run as handed. Any refusal is
// returned; nothing is written.
func (s *Service) Handoff(ctx context.Context, l Launch, runID int64, decide func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("approvals: begin handoff: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	app, err := scanApproval(tx.QueryRowContext(ctx, selectCols+` WHERE a.project_id = ? AND a.id = ?`, l.Approval.ProjectID, l.Approval.ID))
	if err != nil {
		return err
	}
	if app.Status != StatusApproved {
		return &NotPendingError{Status: app.Status}
	}
	if l.ScheduleID != 0 {
		if err := scheduleLiveIn(ctx, tx, app.ProjectID, l.ScheduleID, app.ID); err != nil {
			return err
		}
	}
	if err := s.checkBoundIn(ctx, tx, app); err != nil {
		return err
	}
	if err := decide(tx); err != nil {
		return err
	}
	if l.Recheck != nil {
		if err := l.Recheck(ctx); err != nil {
			return err
		}
	}
	held, err := revisions.HeldIn(ctx, tx, revisions.Hold{SnapshotID: app.snapshotID, Kind: revisions.HoldLaunch, Claim: l.Claim})
	if err != nil {
		return err
	}
	if !held {
		return revisions.ErrUnavailable
	}
	now := s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET handed_at = ?, approval_id = ?, revision_role = ? WHERE id = ?`,
		now, app.ID, l.Role, runID); err != nil {
		return fmt.Errorf("approvals: record the handoff of run %d: %w", runID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE revision_holds SET handed_at = ?, run_id = ? WHERE kind = 'launch' AND claim = ?`,
		now, runID, l.Claim); err != nil {
		return fmt.Errorf("approvals: record the handoff of run %d: %w", runID, err)
	}
	return tx.Commit()
}

// EndLaunch lets go of a launch's holds once runs.Start has returned: the
// run has its own copy of the files by then.
func (s *Service) EndLaunch(ctx context.Context, claim string) {
	if s.revs != nil && claim != "" {
		_ = s.revs.Drop(context.WithoutCancel(ctx), claim)
	}
}
