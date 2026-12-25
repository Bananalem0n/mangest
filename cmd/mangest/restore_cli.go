package main

import (
	"archive/tar"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"mangest/internal/secrets"
	"mangest/internal/store"
)

// runRestore unpacks a backup made by mangest backup into a new, empty
// data folder, with owner-only permissions. The master key is not in a
// backup: --key-file copies it in, as master.key.
func runRestore(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest restore", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "", "new `folder` to restore into; it must be missing or empty")
	keyFile := flags.String("key-file", "", "the master key the backup's credentials were sealed with, copied in as master.key")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest restore backup.tar --data ./data [--key-file master.key]\n\nRestores a backup from mangest backup into a new, empty data folder.\nStop nothing: the folder is new. Then start mangest with --data on it.\n")
		flags.PrintDefaults()
	}
	// The backup may come before or after the flags.
	var archive string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		archive, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if archive == "" && flags.NArg() > 0 {
		archive = flags.Arg(0)
		if err := flags.Parse(flags.Args()[1:]); err != nil {
			return 2
		}
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest restore: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if archive == "" || *dataDir == "" {
		fmt.Fprintln(stderr, "mangest restore: give the backup and --data, for example mangest restore backup.tar --data ./data.")
		return 2
	}
	if err := restore(ctx, archive, *dataDir, *keyFile); err != nil {
		fmt.Fprintf(stderr, "mangest restore: %v\n", err)
		return 1
	}
	if *keyFile == "" {
		fmt.Fprintf(stdout, "Restored %s into %s. No master key was given: put the key the credentials were sealed with at %s, or start mangest with --key-file.\n",
			archive, *dataDir, filepath.Join(*dataDir, "master.key"))
	} else {
		fmt.Fprintf(stdout, "Restored %s into %s, with its master key. Start mangest with --data %s.\n", archive, *dataDir, *dataDir)
	}
	return 0
}

func restore(ctx context.Context, archive, dataDir, keyFile string) (err error) {
	if entries, err := os.ReadDir(dataDir); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s is not empty. Restore into a new folder, so nothing there is overwritten", dataDir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var key []byte
	if keyFile != "" {
		if _, err := secrets.Load(keyFile); err != nil {
			return fmt.Errorf("the key file: %w", err)
		}
		if key, err = os.ReadFile(keyFile); err != nil {
			return err
		}
		defer secrets.Zero(key)
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return err
	}
	// The folder was empty: on any failure, leave it empty again.
	defer func() {
		if err != nil {
			entries, _ := os.ReadDir(dataDir)
			for _, e := range entries {
				_ = os.RemoveAll(filepath.Join(dataDir, e.Name()))
			}
		}
	}()

	sawDB := false
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the backup: %w", err)
		}
		name := path.Clean(hdr.Name)
		if name == "master.key" {
			return fmt.Errorf("the backup holds master.key; restore archives cannot contain the master key")
		}
		// Every entry must land inside the folder: no absolute path, no
		// "..", nothing but plain files.
		if !filepath.IsLocal(filepath.FromSlash(name)) || strings.Contains(hdr.Name, `\`) {
			return fmt.Errorf("the backup holds %q, which would land outside %s; nothing was restored", hdr.Name, dataDir)
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("the backup holds %q, which is not a plain file; nothing was restored", hdr.Name)
		}
		dst := filepath.Join(dataDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, cerr := io.Copy(out, tr)
		if err := errors.Join(cerr, out.Close()); err != nil {
			return err
		}
		if name == store.FileName {
			sawDB = true
		}
	}
	if !sawDB {
		return fmt.Errorf("%s holds no %s, so it is not a mangest backup; nothing was restored", archive, store.FileName)
	}
	if key != nil {
		dst := filepath.Join(dataDir, "master.key")
		if err := os.WriteFile(dst, key, 0o600); err != nil {
			return err
		}
		if err := os.Chmod(dst, 0o600); err != nil {
			return err
		}
	}
	// The restored database opens, and is brought to this version. When a key
	// was supplied, authenticate it against every stored credential before
	// reporting success; otherwise restore remains an intentional offline mode.
	st, err := store.Open(ctx, dataDir)
	if err != nil {
		return fmt.Errorf("the restored database does not open: %w", err)
	}
	if key != nil {
		masterKey, kerr := secrets.ParseKey(key)
		if kerr != nil {
			_ = st.Close()
			return fmt.Errorf("the supplied master key is invalid: %w", kerr)
		}
		if verr := secrets.ValidateDB(ctx, st.DB(), masterKey); verr != nil {
			_ = st.Close()
			return fmt.Errorf("the supplied master key cannot decrypt restored credentials: %w", verr)
		}
	}
	return st.Close()
}
