package repos

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrPinReleased means a Pin was used after Release.
var ErrPinReleased = errors.New("repos: the repository's pin was released")

// Pin holds one repository's lock until Release. While it is held no sync,
// scan, export or delete of that repository runs except through the Pin,
// so a sync, a scan and an export done through it all see one commit and
// one checkout. Starting a run uses it: the commit it syncs is the commit
// it checks the playbook against and the commit whose files it runs.
type Pin struct {
	s  *Service
	id int64

	mu       sync.Mutex
	unlock   func()
	released bool
}

// Pin waits for the repository's lock, or for ctx to end, and holds it
// until Release. It does not check that the repository is recorded: each
// call through the Pin does.
func (s *Service) Pin(ctx context.Context, id int64) (*Pin, error) {
	unlock, err := s.locks.lock(ctx, id)
	if err != nil {
		return nil, err
	}
	return &Pin{s: s, id: id, unlock: unlock}, nil
}

// Release frees the repository's lock. It may be called more than once.
func (p *Pin) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.released {
		p.released = true
		p.unlock()
	}
}

// do runs f while the Pin is held. Release waits for f to end.
func (p *Pin) do(f func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.released {
		return ErrPinReleased
	}
	return f()
}

// Sync is Service.Sync on the pinned repository.
func (p *Pin) Sync(ctx context.Context) (repo Repository, err error) {
	err = p.do(func() error {
		repo, err = p.s.sync(ctx, p.id, false)
		return err
	})
	return repo, err
}

// Scan is Service.Scan on the pinned repository.
func (p *Pin) Scan(ctx context.Context) (sc Scan, err error) {
	err = p.do(func() error {
		sc, err = p.s.scan(ctx, p.id)
		return err
	})
	return sc, err
}

// Export is Service.Export on the pinned repository, which id must name.
// It makes a Pin a source of files for a run.
func (p *Pin) Export(ctx context.Context, id int64, commit, dest string) error {
	if id != p.id {
		return fmt.Errorf("repos: export of repository %d through the pin of repository %d", id, p.id)
	}
	return p.do(func() error { return p.s.export(ctx, id, commit, dest) })
}
