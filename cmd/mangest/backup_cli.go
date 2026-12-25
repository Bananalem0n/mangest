package main

import (
	"archive/tar"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"mangest/internal/runs"
	"mangest/internal/store"
)

// pruneEvery is how often old run files are looked for.
const pruneEvery = time.Hour

// prune deletes old run output and artifacts now and then every
// pruneEvery, until ctx ends. Both ages zero means it never starts.
func prune(ctx context.Context, rns *runs.Service, log *slog.Logger, logsAge, artifactsAge time.Duration) {
	if logsAge <= 0 && artifactsAge <= 0 {
		return
	}
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		n, err := rns.Prune(ctx, logsAge, artifactsAge)
		if n > 0 {
			log.Info("deleted the output and artifacts of old runs", "runs", n)
		}
		if err != nil && ctx.Err() == nil {
			log.Warn("could not delete every old run file. mangest tries again in an hour", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// runBackup writes a tar of the database, taken with VACUUM INTO so a
// running mangest keeps working, and the known_hosts files. The master key
// is left out on purpose: a backup that holds both the database and its
// key hands every stored credential to whoever gets the file. Checkouts are
// left out too: the first sync after a restore clones them again.
//
// ponytail: run output and artifacts are not in the backup. Add a
// --with-runs flag when someone needs them restored.
func runBackup(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest backup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "./data", "`folder` mangest keeps its data in")
	out := flags.String("out", "", "`file` to write the backup to, as a tar; it must not exist yet")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest backup [--data ./data] --out backup.tar\n\nWrites the database and known_hosts files to one tar. mangest may keep running.\nThe master key is not included: keep master.key somewhere else.\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest backup: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if *dataDir == "" || *out == "" {
		fmt.Fprintln(stderr, "mangest backup: give both --data and --out, for example --data ./data --out backup.tar.")
		return 2
	}
	if _, err := os.Stat(filepath.Join(*dataDir, store.FileName)); err != nil {
		fmt.Fprintf(stderr, "mangest backup: no mangest database in %s: %v\n", *dataDir, err)
		return 1
	}
	if err := backup(ctx, *dataDir, *out); err != nil {
		fmt.Fprintf(stderr, "mangest backup: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Wrote %s. It does not hold master.key: keep that file safe somewhere else, or the stored credentials cannot be read after a restore.\n", *out)
	return 0
}

func backup(ctx context.Context, dataDir, out string) (err error) {
	// O_EXCL: never overwrite a file the user already has.
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(out)
		}
	}()

	tmp, err := os.MkdirTemp("", "mangest-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	snap := filepath.Join(tmp, store.FileName)
	// store.Open would run migrations on the data folder; a backup must not
	// change it, so the snapshot is taken on a plain handle.
	st, err := store.OpenSnapshotSource(ctx, dataDir)
	if err != nil {
		return err
	}
	_, verr := st.ExecContext(ctx, `VACUUM INTO ?`, snap)
	if err := errors.Join(verr, st.Close()); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}

	tw := tar.NewWriter(f)
	add := func(src, name string) error {
		info, err := os.Lstat(src)
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(name)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		r, err := os.Open(src)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.Copy(tw, r)
		return err
	}
	if err := add(snap, store.FileName); err != nil {
		return err
	}
	if err := add(filepath.Join(dataDir, "known_hosts"), "known_hosts"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	hosts, _ := filepath.Glob(filepath.Join(dataDir, "projects", "*", "known_hosts"))
	// Each server's confirmed host key; without them a restored mangest
	// refuses every run until each key is confirmed again.
	keys, _ := filepath.Glob(filepath.Join(dataDir, "projects", "*", "known_hosts.d", "[0-9]*"))
	// Each project's confirmed git host keys; without them a restored mangest
	// refuses to sync over ssh until each host is confirmed again.
	gitKeys, _ := filepath.Glob(filepath.Join(dataDir, "projects", "*", "known_hosts.d", "git"))
	for _, h := range slices.Concat(hosts, keys, gitKeys) {
		rel, err := filepath.Rel(dataDir, h)
		if err != nil {
			return err
		}
		if err := add(h, rel); err != nil {
			return err
		}
	}
	return tw.Close()
}
