package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mangest/internal/secrets"
	"mangest/internal/store"
)

func runRotateKey(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest rotate-key", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "./data", "`folder` for the database and master key")
	keyFile := flags.String("key-file", "", "existing master key `file` (defaults to <data>/master.key)")
	newKeyFile := flags.String("new-key-file", "", "replacement master key `file`; if omitted when using <data>/master.key, generates a new key in place")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest rotate-key [--data ./data] [--key-file path] [--new-key-file path]\n\nRe-encrypts every credential under a replacement master key.\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest rotate-key: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "mangest rotate-key: --data is empty")
		return 2
	}

	unlock, err := lockDataDir(*dataDir)
	if errors.Is(err, errDataInUse) {
		fmt.Fprintf(stderr, "mangest rotate-key: another mangest is using %s; stop it before rotating keys\n", *dataDir)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangest rotate-key: lock data folder: %v\n", err)
		return 1
	}
	defer func() { _ = unlock() }()

	oldPath := *keyFile
	if oldPath == "" {
		oldPath = filepath.Join(*dataDir, "master.key")
	}
	oldKey, err := secrets.Load(oldPath)
	if err != nil {
		fmt.Fprintf(stderr, "mangest rotate-key: load current key: %v\n", err)
		return 1
	}

	var newKey *secrets.Key
	if *newKeyFile != "" {
		newKey, err = secrets.Load(*newKeyFile)
		if err != nil {
			fmt.Fprintf(stderr, "mangest rotate-key: load new key: %v\n", err)
			return 1
		}
	} else {
		if *keyFile != "" {
			fmt.Fprintln(stderr, "mangest rotate-key: --new-key-file is required when --key-file is set")
			return 2
		}
		newKey, err = secrets.GenerateKey()
		if err != nil {
			fmt.Fprintf(stderr, "mangest rotate-key: %v\n", err)
			return 1
		}
	}

	st, err := store.Open(ctx, *dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "mangest rotate-key: open database: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	var target, stagedPath string
	if *keyFile == "" {
		target = filepath.Join(*dataDir, "master.key")
		stagedPath = target + ".new"
		if err := secrets.SaveHex(stagedPath, newKey); err != nil {
			fmt.Fprintf(stderr, "mangest rotate-key: stage new key %s: %v\n", stagedPath, err)
			return 1
		}
		if err := secrets.SaveHex(target+".old", oldKey); err != nil {
			_ = os.Remove(stagedPath)
			fmt.Fprintf(stderr, "mangest rotate-key: back up previous key %s.old: %v\n", target, err)
			return 1
		}
	}

	n, err := secrets.RotateDB(ctx, st.DB(), oldKey, newKey)
	if err != nil {
		if stagedPath != "" {
			_ = os.Remove(stagedPath)
		}
		fmt.Fprintf(stderr, "mangest rotate-key: %v\n", err)
		return 1
	}
	if target != "" {
		if err := os.Rename(stagedPath, target); err != nil {
			fmt.Fprintf(stderr, "mangest rotate-key: install %s from %s after rotating %d credentials: %v\n", target, stagedPath, n, err)
			return 1
		}
	}
	fmt.Fprintf(stdout, "Rotated %d credentials.\n", n)
	return 0
}
