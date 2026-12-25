package servers

import (
	"context"
	"strings"
)

// What the repos package uses for the repository's git host
// (docs/api-slice-7.md, "The repository's git host"), so git and servers
// share one scanner, one parser and one way of writing a key file.

// HostKeyLine is one key a host sent, or one line of a known-hosts file.
type HostKeyLine struct {
	Type, Blob, Fingerprint string
}

func exported(keys []keyLine) []HostKeyLine {
	out := make([]HostKeyLine, len(keys))
	for i, k := range keys {
		out[i] = HostKeyLine{Type: k.typ, Blob: k.blob, Fingerprint: k.fp}
	}
	return out
}

// ScanHostKeys asks address and port for their host keys with ssh-keyscan,
// as a server's scan does. It writes nothing. Errors: ErrKeyscanMissing, or
// a *FieldError (field host_key) when no key came back.
func ScanHostKeys(ctx context.Context, address string, port int) ([]HostKeyLine, error) {
	keys, err := scanHostKeys(ctx, address, port)
	if err != nil {
		return nil, err
	}
	return exported(keys), nil
}

// KnownHostsLines returns the keys the known-hosts file at path holds for
// address and port, in the file's order. A missing file holds none. Hashed
// names and marked lines are not read.
func KnownHostsLines(path, address string, port int) ([]HostKeyLine, error) {
	lines, err := readKnownHosts(path)
	if err != nil {
		return nil, err
	}
	name := knownHostsName(address, port)
	var out []keyLine
	for _, k := range lines {
		if containsString(strings.Split(k.hosts, ","), name) {
			out = append(out, k)
		}
	}
	return exported(out), nil
}

// KnownHostsName is how ssh looks address and port up in a known-hosts
// file.
func KnownHostsName(address string, port int) string { return knownHostsName(address, port) }

// WriteKeyFile replaces path with content through a temporary file in the
// same folder (mode 0600, folder 0700), and returns how to put back what
// was there before.
func WriteKeyFile(path, content string) (restore func() error, err error) {
	return writeKeyFile(path, content)
}

// ValidFingerprint reports whether fp is SHA256: followed by 43 characters
// of unpadded base64, as ssh-keygen -lf prints it.
func ValidFingerprint(fp string) bool { return fingerprintPattern.MatchString(fp) }
