package servers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"mangest/internal/ansible"
	"mangest/internal/sandbox"
)

// Files gives a copy of a repository's files at a commit. *repos.Service
// is one.
type Files interface {
	// Export writes the repository's files at commit into dest, a folder
	// that does not exist yet.
	Export(ctx context.Context, id int64, commit, dest string) error
}

// BackgroundTests is how many connection tests run at once after a
// followed file was read (docs/api-slice-2.md, "What a read changes").
const BackgroundTests = 4

// test runs a connection test of in.srv. A server a followed file lists is
// tested with the file itself, as a run would use it. One the file no
// longer lists is tested with the values it kept, since the file cannot
// name it any more.
func (s *Service) test(ctx context.Context, in testInputs) (Test, error) {
	if s.tester.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, s.tester.Timeout, errTestTimedOut)
		defer cancel()
	}
	if in.file == nil {
		return s.runTester(ctx, in.srv, nil)
	}
	return s.testFromFile(ctx, in.srv, *in.file)
}

// testInputs is what a connection test of a server depends on, read in one
// transaction: the server, and for one a followed file lists, the file's
// settings.
type testInputs struct {
	srv  Server
	file *fileInputs
}

// fileInputs is what a test takes from a followed file's record.
type fileInputs struct {
	repo                    int64
	path, commit, user, key string
	sshCred, becomeCred     *int64
}

// readTestInputs reads what a test of server id of project depends on.
func readTestInputs(ctx context.Context, q querier, project, id int64) (testInputs, error) {
	srv, err := get(ctx, q, project, id)
	if err != nil {
		return testInputs{}, err
	}
	in := testInputs{srv: srv}
	if srv.InventorySourceID == nil || !srv.InInventory {
		return in, nil
	}
	var (
		f                   fileInputs
		sshCred, becomeCred sql.NullInt64
	)
	err = q.QueryRowContext(ctx, `SELECT repository_id, path, read_commit, ssh_user, ssh_key_path, ssh_credential_id, become_credential_id
		FROM inventory_sources WHERE id = ?`, *srv.InventorySourceID).
		Scan(&f.repo, &f.path, &f.commit, &f.user, &f.key, &sshCred, &becomeCred)
	if errors.Is(err, sql.ErrNoRows) {
		// The file is no longer followed, and its servers went with it.
		return testInputs{}, ErrNotFound
	}
	if err != nil {
		return testInputs{}, fmt.Errorf("find the server's inventory file: %w", err)
	}
	if sshCred.Valid {
		v := sshCred.Int64
		f.sshCred = &v
	}
	if becomeCred.Valid {
		v := becomeCred.Int64
		f.becomeCred = &v
	}
	in.file = &f
	return in, nil
}

// sameTest reports whether a test of a is still a test of b: whether
// everything it logs in with is the same. A server whose values changed
// meanwhile was marked not_tested and queued for a test of its own, and an
// older test must not overwrite that. The commit the file was read at is
// left out: a sync that changed nothing the server is made of leaves it
// tested, and queues no test that would replace this one.
func sameTest(a, b testInputs) bool {
	x, y := a.srv, b.srv
	same := x.Connection == y.Connection && x.Address == y.Address && x.SSHPort == y.SSHPort &&
		x.SSHUser == y.SSHUser && x.SSHKeyPath == y.SSHKeyPath && x.UsesSudo == y.UsesSudo &&
		equalInt64Ptr(x.SSHCredentialID, y.SSHCredentialID) &&
		equalInt64Ptr(x.BecomeCredentialID, y.BecomeCredentialID) &&
		x.InInventory == y.InInventory && (a.file == nil) == (b.file == nil)
	if !same || a.file == nil {
		return same
	}
	return a.file.repo == b.file.repo && a.file.path == b.file.path &&
		a.file.user == b.file.user && a.file.key == b.file.key &&
		equalInt64Ptr(a.file.sshCred, b.file.sshCred) &&
		equalInt64Ptr(a.file.becomeCred, b.file.becomeCred)
}

// testFromFile tests srv with the followed file f (withFile). When mangest
// cannot get the repository's files, the test fails with the reason
// instead of running Ansible.
func (s *Service) testFromFile(ctx context.Context, srv Server, f fileInputs) (Test, error) {
	var test Test
	problem, detail, err := s.withFile(ctx, srv, f, func(srv Server, file *ansible.FileInventory) error {
		var err error
		test, err = s.runTester(ctx, srv, file)
		return err
	})
	switch {
	case isTestTimedOut(ctx, err):
		return s.notRun(s.tester.timedOutMessage(srv), ""), nil
	case err != nil:
		return Test{}, err
	case problem != "":
		return s.notRun(problem, detail), nil
	}
	return test, nil
}

// withFile calls fn with srv as the followed file f gives it to Ansible: in
// a copy of its repository at the commit the file was last read at,
// limited to srv. When mangest cannot get that copy, fn is not called and
// problem says why, with detail for a person.
func (s *Service) withFile(ctx context.Context, srv Server, f fileInputs, fn func(srv Server, file *ansible.FileInventory) error) (problem, detail string, err error) {
	reads, err := s.reads.Select(s.isolation)
	if err != nil {
		return "", "", err
	}
	// Isolated, an ssh server is tested only as isolatedSSHEligible says
	// (isolated_ssh.go), and a local one only without keys, credentials or
	// sudo. Both are decided before anything is exported.
	isolatedSSH := reads != nil && isolatedSSHEligible(srv, f)
	if reads != nil && !isolatedSSH && (srv.Connection != ConnectionLocal || srv.UsesSudo || srv.SSHKeyPath != "" || srv.SSHCredentialID != nil || srv.BecomeCredentialID != nil || f.key != "" || f.sshCred != nil || f.becomeCred != nil) {
		return "", "", sandbox.ErrReadCredentials
	}
	repo, path, commit := f.repo, f.path, f.commit
	if s.files == nil {
		return "", "", errors.New("servers: no source of repository files to test a server from a followed file")
	}
	tmp, err := os.MkdirTemp("", "mangest-test-*")
	if err != nil {
		return "", "", fmt.Errorf("create a folder for the repository's files: %w", err)
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "files")
	if err := s.files.Export(ctx, repo, commit, dir); err != nil {
		if ctx.Err() != nil {
			return "", "", context.Cause(ctx)
		}
		return fmt.Sprintf("mangest could not get the repository's files at commit %.12s to test this server with its inventory file. Sync the repository, then test the server again.", commit), err.Error(), nil
	}
	if !fileInside(dir, path) {
		return fmt.Sprintf("%s is not a plain file inside the repository at commit %.12s, so mangest does not test with it. Make it a file in the repository, then sync again.", path, commit), "", nil
	}
	if srv.SSHCredentialID == nil {
		srv.SSHCredentialID = f.sshCred
	}
	if srv.BecomeCredentialID == nil {
		srv.BecomeCredentialID = f.becomeCred
	}
	file := &ansible.FileInventory{Dir: dir, Path: path, User: f.user, KeyFile: f.key}
	if _, err := os.Lstat(filepath.Join(dir, "ansible.cfg")); !errors.Is(err, fs.ErrNotExist) {
		if !fileInside(dir, "ansible.cfg") {
			return fmt.Sprintf("The repository's ansible.cfg at commit %.12s is not a file inside the repository, so mangest does not test with it. Make ansible.cfg a plain file in the repository, or remove it.", commit), "", nil
		}
		file.Config = filepath.Join(dir, "ansible.cfg")
	}
	if isolatedSSH {
		if problem, err := s.checkIsolatedSSHHost(ctx, reads, srv, f, file); problem != "" || err != nil {
			return problem, "", err
		}
	}
	return "", "", fn(srv, file)
}

// notRun is a failed test that did not get as far as Ansible.
func (s *Service) notRun(message, detail string) Test {
	return s.tester.finish([]Check{failed(CheckLogin, message, truncate(detail, maxDetail)), skipped(CheckPython)})
}

// fileInside reports whether name is a regular file inside dir, links
// followed. os.Root refuses a link that leads out of dir.
func fileInside(dir, name string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(filepath.FromSlash(name))
	return err == nil && info.Mode().IsRegular()
}

// background runs connection tests that no request waits for, at most
// BackgroundTests at a time, until Shutdown.
type background struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	queue   []job
	queued  map[job]bool
	workers int
	stopped bool
}

// job is one server to test.
type job struct{ project, id int64 }

func newBackground() *background {
	ctx, cancel := context.WithCancel(context.Background())
	return &background{ctx: ctx, cancel: cancel, queued: map[job]bool{}}
}

// TestLater queues a connection test of each server of project in ids and
// returns at once. A server already waiting is not queued twice; one being
// tested is tested again afterwards, since it may have changed. Nothing is
// queued after Shutdown.
func (s *Service) TestLater(project int64, ids ...int64) {
	if err := s.checkProjectStopped(context.Background(), project); errors.Is(err, ErrProjectStopped) {
		return
	}
	b := s.bg
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return
	}
	for _, id := range ids {
		j := job{project, id}
		if b.queued[j] {
			continue
		}
		b.queued[j] = true
		b.queue = append(b.queue, j)
	}
	for b.workers < BackgroundTests && b.workers < len(b.queue) {
		b.workers++
		b.wg.Add(1)
		go s.work()
	}
}

// work tests queued servers until the queue is empty or Shutdown.
func (s *Service) work() {
	b := s.bg
	defer b.wg.Done()
	for {
		b.mu.Lock()
		if b.stopped || len(b.queue) == 0 {
			b.workers--
			b.mu.Unlock()
			return
		}
		j := b.queue[0]
		b.queue = b.queue[1:]
		delete(b.queued, j)
		b.mu.Unlock()

		_, err := s.Retest(b.ctx, j.project, j.id)
		var untrusted *UntrustedError
		switch {
		case err == nil, b.ctx.Err() != nil, errors.Is(err, ErrNotFound), errors.Is(err, ErrProjectStopped), errors.As(err, &untrusted):
			// Done, stopped by Shutdown, project stopped, server gone, or
			// host key not confirmed; it stays not_tested.
		default:
			s.log.Warn("a connection test after reading an inventory file could not be done. Test the server again from its page",
				"server", j.id, "error", err)
		}
	}
}

// Shutdown stops the connection tests TestLater queued: those waiting are
// dropped, and the Ansible of those running is stopped. It returns once
// every one has ended, or when ctx ends.
func (s *Service) Shutdown(ctx context.Context) error {
	b := s.bg
	b.mu.Lock()
	b.stopped = true
	b.queue = nil
	clear(b.queued)
	b.mu.Unlock()
	b.cancel()
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
