package tasks

import (
	"context"
	"database/sql"
	"time"

	"mangest/internal/credentials"
	"mangest/internal/repos"
)

// Scanner scans a repository's checkout as it is.
type Scanner interface {
	Scan(ctx context.Context, id int64) (repos.Scan, error)
}

// Config is what a Service needs besides the database.
type Config struct {
	// Scans scans checkouts, to check a playbook and read its hosts.
	Scans Scanner
	// Now is time.Now unless a test sets it.
	Now func() time.Time
	// Credentials validates optional default credential_id on credential fields.
	Credentials *credentials.Service
}

// Service keeps tasks.
type Service struct {
	db    *sql.DB
	scans Scanner
	creds *credentials.Service
	now   func() time.Time
}

// New returns a Service on db, which must have the store's migrations.
func New(db *sql.DB, cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Service{db: db, scans: cfg.Scans, creds: cfg.Credentials, now: cfg.Now}
}
