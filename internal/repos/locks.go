package repos

import (
	"context"
	"sync"
)

// locks lets one git operation at a time work on a checkout. git refuses to
// run two at once in one repository, and a delete must not remove a
// checkout a sync is moving.
type locks struct {
	mu sync.Mutex
	m  map[int64]*repoLock
}

type repoLock struct {
	held  chan struct{}
	users int
}

// lock waits for the repository's lock, or for ctx to end.
func (l *locks) lock(ctx context.Context, id int64) (unlock func(), err error) {
	l.mu.Lock()
	rl := l.m[id]
	if rl == nil {
		rl = &repoLock{held: make(chan struct{}, 1)}
		l.m[id] = rl
	}
	rl.users++
	l.mu.Unlock()

	select {
	case rl.held <- struct{}{}:
		return func() {
			<-rl.held
			l.release(id, rl)
		}, nil
	case <-ctx.Done():
		l.release(id, rl)
		return nil, context.Cause(ctx)
	}
}

func (l *locks) release(id int64, rl *repoLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rl.users--; rl.users == 0 {
		delete(l.m, id)
	}
}
