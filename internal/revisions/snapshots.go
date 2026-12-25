// Package revisions keeps what an approval covers (docs/api-execution.md,
// proposed): mangest's own copy of a repository's files at one commit, a
// snapshot, and the binding of the launch inputs mangest controls. A
// snapshot is kept only while something references it (owner ruling 3);
// Git owns history.
package revisions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"mangest/internal/audit"
)

// The states of a snapshot row.
const (
	StateReady    = "ready"
	StateReleased = "released"
	StateMissing  = "missing"
	StateDamaged  = "damaged"

	HoldCapture = "capture"
	HoldLaunch  = "launch"
)

var (
	// ErrUnavailable: the snapshot could not be made, or is not ready
	// (revision_unavailable).
	ErrUnavailable = errors.New("revisions: the approved files are not available")
	// ErrDamaged: a run's copy differs from the snapshot it was made from.
	ErrDamaged = errors.New("revisions: the copy of the approved files had changed")
)

// Exporter writes a repository's files at a commit into a new folder.
// *repos.Service is one.
type Exporter interface {
	Export(ctx context.Context, repositoryID int64, commit, dest string) error
}

// Store keeps snapshots under <data>/revisions.
type Store struct {
	db   *sql.DB
	root string
	src  Exporter
	now  func() time.Time

	// afterExport, when set, is called once a new snapshot's files are
	// written and before its row is recorded. Tests use it.
	afterExport func()
}

// New returns a Store keeping snapshot folders in dataDir/revisions.
func New(db *sql.DB, dataDir string, src Exporter) (*Store, error) {
	if src == nil {
		return nil, errors.New("revisions: no source of repository files")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("revisions: data folder: %w", err)
	}
	root := filepath.Join(abs, "revisions")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("revisions: create %s: %w", root, err)
	}
	return &Store{db: db, root: root, src: src, now: time.Now}, nil
}

// SetAfterExport sets a hook for tests, called between the export of a new
// snapshot and its record.
func (s *Store) SetAfterExport(f func()) { s.afterExport = f }

// Dir is the folder of a snapshot's files.
func (s *Store) Dir(token string) string { return filepath.Join(s.root, token, "files") }

func (s *Store) stamp() string { return s.now().UTC().Truncate(time.Second).Format(time.RFC3339) }

// Hold is a reference that keeps a snapshot until it is dropped.
type Hold struct {
	SnapshotID int64
	Kind       string
	Claim      string
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return hex.EncodeToString(b)
}

// Capture returns a capture hold on the ready snapshot of repository repo
// at commit, making the snapshot first when there is none. The files are
// exported and digested outside any transaction (finding B3); only the
// row and the hold are written, in one short transaction. The caller
// holds the locks of docs/api-execution.md, 4.1.
func (s *Store) Capture(ctx context.Context, project, repo int64, commit string) (Hold, error) {
	claim := randomHex(16)
	if h, ok, err := s.holdReady(ctx, repo, commit, HoldCapture, claim); err != nil || ok {
		return h, err
	}
	token := randomHex(16)
	work := filepath.Join(s.root, ".new-"+token)
	if err := os.Mkdir(work, 0o700); err != nil {
		return Hold{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	files := filepath.Join(work, "files")
	if err := s.src.Export(ctx, repo, commit, files); err != nil {
		_ = removeTree(work)
		return Hold{}, fmt.Errorf("%w: export %.12s: %w", ErrUnavailable, commit, err)
	}
	digest, err := Digest(files)
	if err != nil {
		_ = removeTree(work)
		return Hold{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := os.Rename(work, filepath.Join(s.root, token)); err != nil {
		_ = removeTree(work)
		return Hold{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if s.afterExport != nil {
		s.afterExport()
	}
	var h Hold
	lost := false
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM revision_snapshots WHERE repository_id = ? AND commit_hash = ? AND state = 'ready'`,
			repo, commit).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res, err := tx.ExecContext(ctx, `INSERT INTO revision_snapshots (project_id, repository_id, commit_hash, token, digest, state, created_at)
				VALUES (?, ?, ?, ?, ?, 'ready', ?)`, project, repo, commit, token, digest, s.stamp())
			if err != nil {
				return fmt.Errorf("revisions: record snapshot: %w", err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		case err != nil:
			return fmt.Errorf("revisions: look for snapshot: %w", err)
		default:
			// Another request made the same snapshot meanwhile: hold
			// theirs, and this folder goes once the transaction is done.
			lost = true
		}
		h = Hold{SnapshotID: id, Kind: HoldCapture, Claim: claim}
		return insertHold(ctx, tx, h, s.stamp())
	})
	if err != nil || lost {
		_ = removeTree(filepath.Join(s.root, token))
	}
	if err != nil {
		return Hold{}, err
	}
	return h, nil
}

func (s *Store) holdReady(ctx context.Context, repo int64, commit, kind, claim string) (Hold, bool, error) {
	var h Hold
	found := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM revision_snapshots WHERE repository_id = ? AND commit_hash = ? AND state = 'ready'`,
			repo, commit).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("revisions: look for snapshot: %w", err)
		}
		found = true
		h = Hold{SnapshotID: id, Kind: kind, Claim: claim}
		return insertHold(ctx, tx, h, s.stamp())
	})
	return h, found, err
}

func insertHold(ctx context.Context, tx *sql.Tx, h Hold, now string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO revision_holds (snapshot_id, kind, claim, created_at) VALUES (?, ?, ?, ?)`,
		h.SnapshotID, h.Kind, h.Claim, now); err != nil {
		return fmt.Errorf("revisions: hold snapshot %d: %w", h.SnapshotID, err)
	}
	return nil
}

// HoldIn adds a hold of kind with claim on snapshot id, in tx. It fails
// with ErrUnavailable when the snapshot is not ready.
func HoldIn(ctx context.Context, tx *sql.Tx, id int64, kind, claim string, now time.Time) error {
	if err := ReadyIn(ctx, tx, id); err != nil {
		return err
	}
	return insertHold(ctx, tx, Hold{SnapshotID: id, Kind: kind, Claim: claim}, now.UTC().Truncate(time.Second).Format(time.RFC3339))
}

// ReadyIn fails with ErrUnavailable unless snapshot id is ready.
func ReadyIn(ctx context.Context, q Querier, id int64) error {
	var state string
	err := q.QueryRowContext(ctx, `SELECT state FROM revision_snapshots WHERE id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnavailable
	}
	if err != nil {
		return fmt.Errorf("revisions: read snapshot %d: %w", id, err)
	}
	if state != StateReady {
		return ErrUnavailable
	}
	return nil
}

// HeldIn reports whether hold h still exists, in tx.
func HeldIn(ctx context.Context, q Querier, h Hold) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM revision_holds WHERE snapshot_id = ? AND kind = ? AND claim = ?`,
		h.SnapshotID, h.Kind, h.Claim).Scan(&n); err != nil {
		return false, fmt.Errorf("revisions: read hold: %w", err)
	}
	return n > 0, nil
}

// DropIn deletes the holds with claim, in tx.
func DropIn(ctx context.Context, tx *sql.Tx, claim string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM revision_holds WHERE claim = ?`, claim); err != nil {
		return fmt.Errorf("revisions: drop hold: %w", err)
	}
	return nil
}

// Drop deletes the holds with claim and releases what nothing references
// any more, then deletes the released folders.
func (s *Store) Drop(ctx context.Context, claim string) error {
	var gone []string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := DropIn(ctx, tx, claim); err != nil {
			return err
		}
		var err error
		gone, err = ReleaseIn(ctx, tx, s.now())
		return err
	})
	if err != nil {
		return err
	}
	s.Remove(gone)
	return nil
}

// referenced is the condition under which snapshot r.id is kept
// (docs/api-execution.md, section 7): derived by query, never counted.
const referenced = `(
	EXISTS (SELECT 1 FROM run_approvals a WHERE (a.snapshot_id = r.id OR a.inventory_snapshot_id = r.id)
		AND (a.status = 'pending' OR (a.kind = 'run' AND a.status = 'approved' AND a.run_id IS NULL)))
	OR EXISTS (SELECT 1 FROM task_schedules ts JOIN run_approvals a ON a.id IN (ts.in_force_approval_id, ts.fallback_approval_id)
		WHERE a.snapshot_id = r.id OR a.inventory_snapshot_id = r.id)
	OR EXISTS (SELECT 1 FROM revision_holds h WHERE h.snapshot_id = r.id)
)`

// ReleaseIn marks released, in tx, each ready snapshot nothing references,
// and each one of a deleted repository nothing holds, with
// project.revision_released in the trail, and returns their tokens.
// Their folders are deleted with Remove once tx has committed: a claim
// needs a ready row and takes the same write lock, so it cannot see a row
// as ready whose folder is going.
func ReleaseIn(ctx context.Context, tx *sql.Tx, now time.Time) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id, r.project_id, r.repository_id, r.commit_hash, r.token FROM revision_snapshots r
		WHERE r.state = 'ready' AND (NOT `+referenced+` OR (
			NOT EXISTS (SELECT 1 FROM repositories rp WHERE rp.id = r.repository_id)
			AND NOT EXISTS (SELECT 1 FROM revision_holds h WHERE h.snapshot_id = r.id)))`)
	if err != nil {
		return nil, fmt.Errorf("revisions: find unreferenced snapshots: %w", err)
	}
	type gone struct {
		id, project, repo int64
		commit, token     string
	}
	var list []gone
	for rows.Next() {
		var g gone
		if err := rows.Scan(&g.id, &g.project, &g.repo, &g.commit, &g.token); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	at := now.UTC().Truncate(time.Second)
	var tokens []string
	for _, g := range list {
		if _, err := tx.ExecContext(ctx, `UPDATE revision_snapshots SET state = 'released', released_at = ? WHERE id = ? AND state = 'ready'`,
			at.Format(time.RFC3339), g.id); err != nil {
			return nil, fmt.Errorf("revisions: release snapshot %d: %w", g.id, err)
		}
		if err := audit.Record(audit.WithActor(ctx, audit.Mangest), tx, audit.Event{
			ProjectID: g.project, Action: "project.revision_released", SubjectType: "repository", SubjectID: g.repo,
			Changes: audit.Changes{"repository": [2]any{g.repo, g.repo}, "commit": [2]any{g.commit, nil}}, At: at,
		}); err != nil {
			return nil, err
		}
		tokens = append(tokens, g.token)
	}
	return tokens, nil
}

// Remove deletes the folders of released snapshots. A folder left by a
// failure is removed by the next Sweep.
func (s *Store) Remove(tokens []string) {
	for _, t := range tokens {
		if validToken(t) {
			_ = removeTree(filepath.Join(s.root, t))
		}
	}
}

// Release runs ReleaseIn in a transaction of its own, then Remove.
func (s *Store) Release(ctx context.Context) error {
	var gone []string
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		gone, err = ReleaseIn(ctx, tx, s.now())
		return err
	}); err != nil {
		return err
	}
	s.Remove(gone)
	return nil
}

// ReleaseRepositoryIn marks every snapshot of repository repo released, in
// the transaction that deletes it, but one a launch or a capture holds
// now: its folder stays until the hold goes, and ReleaseIn then releases
// it, its repository being gone. Sweep removes the folders.
func ReleaseRepositoryIn(ctx context.Context, tx *sql.Tx, repo int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE revision_snapshots SET state = 'released', released_at = ?
		WHERE repository_id = ? AND state <> 'released'
		AND NOT EXISTS (SELECT 1 FROM revision_holds h WHERE h.snapshot_id = revision_snapshots.id)`,
		now.UTC().Truncate(time.Second).Format(time.RFC3339), repo); err != nil {
		return fmt.Errorf("revisions: release the snapshots of repository %d: %w", repo, err)
	}
	return nil
}

// ReleaseRepository releases the snapshots of a deleted repository and
// deletes their folders (docs/api-execution.md, section 7).
func (s *Store) ReleaseRepository(ctx context.Context, repo int64) error {
	if err := s.inTx(ctx, func(tx *sql.Tx) error { return ReleaseRepositoryIn(ctx, tx, repo, s.now()) }); err != nil {
		return err
	}
	return s.Sweep(ctx, false)
}

// Sweep cleans up after a crash, a delete or a restore (section 7). At
// mangest's start (atStart), before any request or run: unfinished
// folders, folders with no ready row, and every hold, handed or not. At any
// time: ready rows whose folder is gone become missing,
// whatever is no longer referenced is released, and the folders of rows
// that are not ready are deleted. Outside a start, a folder with no row may
// be a capture in progress, so it is left.
func (s *Store) Sweep(ctx context.Context, atStart bool) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if atStart {
			// Every hold belongs to a call of the process that took it, and
			// none survives a restart: a run handed to Ansible had its own
			// copy, and its end is recorded as restarted. So all of them go,
			// handed launch holds included.
			if _, err := tx.ExecContext(ctx, `DELETE FROM revision_holds`); err != nil {
				return fmt.Errorf("revisions: drop stale holds: %w", err)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, token FROM revision_snapshots WHERE state = 'ready'`)
		if err != nil {
			return err
		}
		var missing []int64
		for rows.Next() {
			var id int64
			var token string
			if err := rows.Scan(&id, &token); err != nil {
				rows.Close()
				return err
			}
			if info, err := os.Stat(s.Dir(token)); err != nil || !info.IsDir() {
				missing = append(missing, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range missing {
			if _, err := tx.ExecContext(ctx, `UPDATE revision_snapshots SET state = 'missing' WHERE id = ?`, id); err != nil {
				return err
			}
		}
		_, err = ReleaseIn(ctx, tx, s.now())
		return err
	})
	if err != nil {
		return err
	}
	ready := map[string]bool{}
	rows, err := s.db.QueryContext(ctx, `SELECT token, state FROM revision_snapshots`)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for rows.Next() {
		var t, state string
		if err := rows.Scan(&t, &state); err != nil {
			rows.Close()
			return err
		}
		known[t] = true
		ready[t] = ready[t] || state == StateReady
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("revisions: read %s: %w", s.root, err)
	}
	for _, e := range entries {
		name := e.Name()
		if ready[name] || (!atStart && !known[name]) {
			continue
		}
		_ = removeTree(filepath.Join(s.root, name))
	}
	return nil
}

// MarkDamaged records that snapshot id's files changed under mangest.
func (s *Store) MarkDamaged(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE revision_snapshots SET state = 'damaged' WHERE id = ? AND state = 'ready'`, id)
	return err
}

// Snapshot is a snapshot row, its digest included: internal, never
// returned by the API.
type Snapshot struct {
	ID           int64
	RepositoryID int64
	Commit       string
	Token        string
	Digest       string
	State        string
}

// Get reads snapshot id.
func (s *Store) Get(ctx context.Context, id int64) (Snapshot, error) {
	var sn Snapshot
	err := s.db.QueryRowContext(ctx, `SELECT id, repository_id, commit_hash, token, digest, state FROM revision_snapshots WHERE id = ?`, id).
		Scan(&sn.ID, &sn.RepositoryID, &sn.Commit, &sn.Token, &sn.Digest, &sn.State)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, ErrUnavailable
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("revisions: read snapshot %d: %w", id, err)
	}
	return sn, nil
}

// Source gives a run the files of snapshot sn: runs.Source and
// inventory copies use it, so a bound launch never reads mangest's
// checkout or reaches the Git host.
func (s *Store) Source(sn Snapshot) Source {
	return Source{dir: s.Dir(sn.Token), repo: sn.RepositoryID, commit: sn.Commit}
}

// Source is a snapshot as a source of a repository's files.
type Source struct {
	dir    string
	repo   int64
	commit string
}

// Export copies the snapshot's files into dest, which must not exist. It
// refuses any repository or commit but the snapshot's.
func (src Source) Export(ctx context.Context, repo int64, commit, dest string) error {
	if repo != src.repo || commit != src.commit {
		return fmt.Errorf("revisions: export of repository %d at %.12s from the snapshot of %d at %.12s", repo, commit, src.repo, src.commit)
	}
	return copyTree(ctx, src.dir, dest)
}

// copyTree copies the regular files, folders and links of from into to,
// links as links, never followed.
func copyTree(ctx context.Context, from, to string) error {
	if err := os.Mkdir(to, 0o700); err != nil {
		return fmt.Errorf("revisions: copy: %w", err)
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		rel, err := filepath.Rel(from, p)
		if err != nil || rel == "." {
			return err
		}
		dst := filepath.Join(to, rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(target, dst)
		case d.IsDir():
			return os.Mkdir(dst, 0o700)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			return copyFile(p, dst, info.Mode().Perm())
		}
		return fmt.Errorf("revisions: copy: %s is not a file, folder or link", rel)
	})
}

func copyFile(from, to string, perm fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Digest is a SHA-256 over a folder's tree: each entry's path, kind, the
// execute bit and content of a file, and the target of a link. It detects
// an accidental change; it is not protection against a playbook that runs
// as mangest's own user (docs/api-execution.md, 6.1 step 5).
func Digest(dir string) (string, error) {
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("revisions: digest: %w", err)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		info, err := os.Lstat(p)
		if err != nil {
			return "", fmt.Errorf("revisions: digest: %w", err)
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(h, "L %q %q\n", filepath.ToSlash(rel), target)
		case info.IsDir():
			fmt.Fprintf(h, "D %q\n", filepath.ToSlash(rel))
		default:
			f, err := os.Open(p)
			if err != nil {
				return "", err
			}
			fh := sha256.New()
			_, err = io.Copy(fh, f)
			f.Close()
			if err != nil {
				return "", err
			}
			fmt.Fprintf(h, "F %q %t %x\n", filepath.ToSlash(rel), info.Mode().Perm()&0o111 != 0, fh.Sum(nil))
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func validToken(t string) bool {
	if len(t) != 32 {
		return false
	}
	return strings.Trim(t, "0123456789abcdef") == ""
}

func removeTree(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("revisions: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
