//go:build unix

package ansible

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestIsolatedFileSSHExample(t *testing.T) {
	dir := filepath.Join("..", "..", "examples", "home-servers")
	names, err := CheckUnitFile(dir, "inventory/servers.yml")
	if err != nil || len(names) != 2 {
		t.Fatalf("home inventory shape: hosts=%d err=%v", len(names), err)
	}
	for _, nested := range []string{"db_password: synthetic-only", "server-web: '{{ hidden }}'", "server-web:\n          nested_token: synthetic-only"} {
		body := "all:\n  hosts:\n    web-1:\n      cis_accepted:\n        " + nested + "\n"
		if _, err := CheckUnitFile(writeUnitFile(t, body), "hosts.yml"); err == nil || strings.Contains(err.Error(), "synthetic-only") {
			t.Fatal("unsafe nested setting accepted or printed")
		}
	}
}
