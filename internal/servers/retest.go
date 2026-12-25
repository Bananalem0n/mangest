package servers

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Retest runs a fresh connection test on a server of project, records it,
// and returns the server as it is once the test is saved. A test cut short
// by ctx records nothing, and so does one of values the server no longer
// has: it was changed while it was tested, and Retest returns it as it is
// now. Errors: ErrNotFound, including for a server deleted while it was
// tested, *UntrustedError for an ssh server whose host key is not
// confirmed, ansible.ErrNotInstalled, or the context's cause.
func (s *Service) Retest(ctx context.Context, project, id int64) (Server, error) {
	if err := s.checkProjectStopped(ctx, project); err != nil {
		return Server{}, err
	}
	var in testInputs
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		in, err = readTestInputs(ctx, tx, project, id)
		return err
	})
	if err != nil {
		return Server{}, err
	}
	if !in.srv.testAllowed() {
		return Server{}, HostKeyError([]Server{in.srv})
	}
	testCtx := ctx
	if s.tester.Timeout > 0 {
		var cancel context.CancelFunc
		testCtx, cancel = context.WithTimeoutCause(ctx, s.tester.Timeout, errTestTimedOut)
		defer cancel()
	}
	test, err := s.test(testCtx, in)
	if err != nil {
		return Server{}, err
	}
	testJSON, err := encodeTest(test)
	if err != nil {
		return Server{}, err
	}
	// The test can take 30 seconds, and the server may be changed
	// meanwhile, moved to another environment for one. The answer is read
	// back in the transaction that saves the test, so it is the record as
	// saved, not the one the test started from.
	var srv Server
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now, err := readTestInputs(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if !sameTest(in, now) {
			srv = now.srv
			return nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE servers SET status = ?, tested_at = ?, test_json = ?
			WHERE project_id = ? AND id = ?`, statusOf(test), testedAt(test), testJSON, project, id)
		if err != nil {
			return fmt.Errorf("save test: %w", err)
		}
		if err := oneRow(res); err != nil {
			return err
		}
		if now.srv.HostKeyState == HostKeyChanged && now.srv.keyKept && loginPassed(test) {
			if err := clearChange(ctx, tx, project, now.srv, s.now().UTC().Truncate(time.Second)); err != nil {
				return err
			}
		}
		srv, err = get(ctx, tx, project, id)
		return err
	})
	if err != nil {
		return Server{}, err
	}
	if hostKeyRefused(test) {
		if err := s.SeeHostKeys(testCtx, project, []int64{id}, "connection_test"); err != nil {
			s.log.Warn("mangest could not scan a server whose host key ssh refused", "server", id, "error", err)
		}
		if again, err := s.Get(ctx, project, id); err == nil {
			srv = again
		}
	}
	return s.afterTest(ctx, srv), nil
}

func loginPassed(t Test) bool {
	return len(t.Checks) > 0 && t.Checks[0].Name == CheckLogin && t.Checks[0].Status == StatusPassed
}

func hostKeyRefused(t Test) bool {
	return len(t.Checks) > 0 && t.Checks[0].Name == CheckLogin && t.Checks[0].Message == msgHostKeyRefused
}
