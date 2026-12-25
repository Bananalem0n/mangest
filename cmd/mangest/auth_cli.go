package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"mangest/internal/auth"
	"mangest/internal/store"
)

func runSetPassword(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("mangest set-password", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data", "./data", "`folder` for the database, created if missing")
	email := flags.String("email", "admin@localhost", "`email` of the user whose password to set")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest set-password [--data ./data] [--email admin@localhost]\n\nReads the new password from standard input.\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest set-password: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "mangest set-password: --data is empty")
		return 2
	}
	r := bufio.NewReader(stdin)
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(stderr, "mangest set-password: read password: %v\n", err)
		return 1
	}
	password := strings.TrimRight(line, "\r\n")
	if ferr := auth.ValidatePassword("password", password); ferr != nil {
		fmt.Fprintf(stderr, "mangest set-password: %s\n", ferr.Message)
		return 2
	}

	st, err := store.Open(ctx, *dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "mangest set-password: open data folder: %v\n", err)
		return 1
	}
	defer st.Close()

	svc := auth.New(st.DB(), auth.Config{})
	person, err := svc.SetPasswordByEmail(ctx, *email, password)
	if err != nil {
		var fe *auth.FieldError
		if errors.As(err, &fe) {
			fmt.Fprintf(stderr, "mangest set-password: %s\n", fe.Message)
			return 2
		}
		if errors.Is(err, auth.ErrUserNotFound) {
			fmt.Fprintf(stderr, "mangest set-password: no user with email %q\n", *email)
			return 1
		}
		fmt.Fprintf(stderr, "mangest set-password: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Password updated for %s (%s). Existing sessions for this account were signed out.\n", person.DisplayName, person.Email)
	return 0
}
