package schedules

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"mangest/internal/approvals"
)

// Service manages recurring task schedules and executes due schedules.
type Service struct {
	db        *sql.DB
	now       func() time.Time
	mu        sync.Mutex
	runner    RunnerFunc
	approvals *approvals.Service
	capture   Capture
	log       *slog.Logger
}

// SetCapture gives the service the capture of a request's revision.
// Without it, a schedule that needs approval cannot be asked for, and is
// saved held with no request (fail closed).
func (s *Service) SetCapture(c Capture) {
	s.mu.Lock()
	s.capture = c
	s.mu.Unlock()
}

func (s *Service) captureFn() Capture {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.capture
}

// bind captures sch's revision when it needs approval, outside any
// transaction. The holds it takes are let go with drop.
func (s *Service) bind(ctx context.Context, sch Schedule) (*approvals.Bound, error) {
	c := s.captureFn()
	if c == nil || s.approvalsService() == nil {
		return nil, nil
	}
	return c(ctx, sch)
}

func (s *Service) drop(ctx context.Context, b *approvals.Bound) {
	if a := s.approvalsService(); a != nil && b != nil {
		a.DropCapture(ctx, b)
	}
}

// matches reports whether b was captured for sch as it is now: the same
// task version, servers, values and switches.
func matches(b *approvals.Bound, sch Schedule) bool {
	if b == nil {
		return false
	}
	in := b.Binding.Input
	want, _ := json.Marshal(sch.Values)
	got, _ := json.Marshal(in.Values)
	return in.TaskVersion == sch.taskVersion && slices.Equal(in.ServerIDs, sch.ServerIDs) && bytes.Equal(want, got) &&
		in.DryRun == sch.DryRun && in.ShowDiff == sch.ShowDiff
}

// New constructs a schedule Service backed by db.
func New(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now}
}

// SetRunner attaches the callback invoked when a schedule becomes due.
func (s *Service) SetRunner(fn RunnerFunc) {
	s.mu.Lock()
	s.runner = fn
	s.mu.Unlock()
}

// SetClock replaces the clock the service reads, for tests.
func (s *Service) SetClock(now func() time.Time) {
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}

func (s *Service) clock() time.Time {
	s.mu.Lock()
	now := s.now
	s.mu.Unlock()
	return now()
}

// SetLogger sets where StartLoop writes the errors of a look for due
// starts. Without it they go to slog's default logger.
func (s *Service) SetLogger(l *slog.Logger) {
	s.mu.Lock()
	s.log = l
	s.mu.Unlock()
}

func (s *Service) logger() *slog.Logger {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

// SetApprovals turns on two-person approval of schedules (D2). Without it
// no schedule needs approval.
func (s *Service) SetApprovals(a *approvals.Service) {
	s.mu.Lock()
	s.approvals = a
	s.mu.Unlock()
}

func (s *Service) approvalsService() *approvals.Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approvals
}

func (s *Service) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("schedules: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
