package repos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mangest/internal/credentials"
)

// gitAuthEnv is the environment git needs for a clone or fetch of a
// repository of project: always the ssh command that reads the project's
// git host key file only and never adds to it, and the credential's key or
// token when credID names one, in a sign-in folder the returned function
// removes.
func (s *Service) gitAuthEnv(ctx context.Context, project int64, credID *int64) ([]string, string, func(), error) {
	noop := func() {}
	ssh := func(keyPath string) string {
		// ssh keeps an option's first value: the pins come first.
		parts := []string{"ssh", "-o", "GlobalKnownHostsFile=/dev/null", "-o", "KnownHostsCommand=none", "-o", "UpdateHostKeys=no"}
		if keyPath != "" {
			parts = append(parts, "-i", shellQuote(keyPath), "-o", "IdentitiesOnly=yes")
		}
		// Double quotes keep a path with spaces one file for ssh, which
		// otherwise reads UserKnownHostsFile as a list.
		return strings.Join(append(parts, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
			"-o", shellQuote(`UserKnownHostsFile="`+s.gitKeyFile(project)+`"`)), " ")
	}
	if credID == nil {
		return []string{"GIT_SSH_COMMAND=" + ssh("")}, "", noop, nil
	}
	if s.creds == nil {
		return nil, "", noop, errors.New("repos: credentials service is not configured")
	}
	kind, val, err := s.creds.Resolve(ctx, project, *credID, credentials.KindGitSSHKey, credentials.KindGitToken)
	if err != nil {
		return nil, "", noop, err
	}
	tmp, err := os.MkdirTemp(s.tmpDir, "mangest-git-auth-*")
	if err != nil {
		return nil, "", noop, fmt.Errorf("create temp git auth dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	if err := os.Chmod(tmp, 0o700); err != nil {
		cleanup()
		return nil, "", noop, err
	}

	switch kind {
	case credentials.KindGitSSHKey:
		keyPath := filepath.Join(tmp, "id_key")
		if err := os.WriteFile(keyPath, []byte(val), 0o600); err != nil {
			cleanup()
			return nil, "", noop, fmt.Errorf("write temp git ssh key: %w", err)
		}
		return []string{"GIT_SSH_COMMAND=" + ssh(keyPath)}, "", cleanup, nil
	case credentials.KindGitToken:
		tokPath := filepath.Join(tmp, "token")
		if err := os.WriteFile(tokPath, []byte(val), 0o600); err != nil {
			cleanup()
			return nil, "", noop, fmt.Errorf("write temp git token: %w", err)
		}
		askpass := filepath.Join(tmp, "askpass.sh")
		script := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\n*Username*|*username*) printf '%%s\\n' 'x-access-token' ;;\n*) cat %s ;;\nesac\n", shellQuote(tokPath))
		if err := os.WriteFile(askpass, []byte(script), 0o700); err != nil {
			cleanup()
			return nil, "", noop, fmt.Errorf("write git askpass helper: %w", err)
		}
		return []string{"GIT_ASKPASS=" + askpass, "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=" + ssh("")}, val, cleanup, nil
	default:
		cleanup()
		return nil, "", noop, fmt.Errorf("repos: unexpected credential kind %q", kind)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func scrubGitError(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	var ge *GitError
	if errors.As(err, &ge) {
		ge.Message = strings.ReplaceAll(ge.Message, secret, "[secret hidden]")
		ge.Output = strings.ReplaceAll(ge.Output, secret, "[secret hidden]")
	}
	var f *failure
	if errors.As(err, &f) {
		f.output = strings.ReplaceAll(f.output, secret, "[secret hidden]")
	}
	return err
}
