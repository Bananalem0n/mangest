// Package approvals keeps the two-person approval requests of
// docs/api-slice-7.md: a request to run a task, or to let a schedule start,
// on servers in a protected environment with require_approval on.
package approvals

import (
	"context"
	"database/sql"
	"time"

	"mangest/internal/revisions"
)

type Service struct {
	db   *sql.DB
	now  func() time.Time
	revs *revisions.Store
	// selfReviewOn is the host's opt-in to self-review (AllowSelfReview).
	// The zero value is the lock: no self-review, whatever an environment
	// says, so a Service nobody configured never loosens D12.
	selfReviewOn bool
}

func New(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now}
}

// SetRevisions gives the service the snapshot store, so a decision that
// drops a snapshot's last reference deletes its files promptly.
func (s *Service) SetRevisions(r *revisions.Store) { s.revs = r }

// Revisions is the snapshot store, or nil.
func (s *Service) Revisions() *revisions.Store { return s.revs }

// release deletes what nothing references any more, after a commit. A
// failure only keeps files longer: the next sweep catches them.
func (s *Service) release(ctx context.Context) {
	if s.revs != nil {
		_ = s.revs.Release(context.WithoutCancel(ctx))
	}
}
