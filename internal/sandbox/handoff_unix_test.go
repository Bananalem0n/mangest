//go:build unix

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestRunnerIdentity(t *testing.T) {
	for _, uid := range []int{0, 1001, 61183, 61184, 65519, 65520} {
		if dynamicID(uid) != (uid == 61184 || uid == 65519) {
			t.Errorf("unexpected decision for %d", uid)
		}
	}
	for _, collision := range []string{"passwd", "group", "lookup error", ""} {
		lookup := func(_ context.Context, db, name string) (bool, error) {
			if name != "mg-run-9" {
				t.Fatal(name)
			}
			if collision == "lookup error" {
				return false, errors.New("lookup failed")
			}
			return db == collision, nil
		}
		m := Systemd{lookup: lookup, Control: func(context.Context, ...string) (string, error) { return inactive, nil }}
		if err := m.Ready(t.Context(), 9); (err == nil) != (collision == "") {
			t.Errorf("%q: %v", collision, err)
		}
	}
}

func TestArtifactHandoff(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "artifacts")
	nested := filepath.Join(root, "nested")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(nested, 0700))
	outside := filepath.Join(base, "outside")
	must(os.Mkdir(outside, 0700))
	keep := filepath.Join(outside, "keep")
	must(os.WriteFile(keep, nil, 0600))
	must(os.Symlink(outside, filepath.Join(root, "linkdir")))
	must(os.Symlink(keep, filepath.Join(nested, "link")))
	must(os.Link(keep, filepath.Join(nested, "hardlink")))
	tmp := filepath.Join(base, "temp")
	must(os.WriteFile(tmp, nil, 0600))
	gid := os.Getegid()
	if gid == 0 {
		gid = 65534
	}
	groups, err := os.Getgroups()
	must(err)
	for _, other := range groups {
		if other > 0 && other != gid && os.Chown(tmp, -1, other) == nil {
			t.Logf("renaming from gid %d for handoff to %d", other, gid)
			break
		}
	}
	must(syscall.Mkfifo(filepath.Join(root, "pipe"), 0600))
	probe := filepath.Join(nested, "probe.json")
	must(os.Rename(tmp, probe))
	must(handoffArtifacts(root, gid))
	for p, want := range map[string]os.FileMode{root: 0700, nested: 0770, probe: 0660, keep: 0600, outside: 0700} {
		st, err := os.Stat(p)
		must(err)
		if (p == nested || p == probe) && int(st.Sys().(*syscall.Stat_t).Gid) != gid {
			t.Errorf("%s: wrong group after handoff", p)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode %v", p, st.Mode())
		}
	}
	if handoffArtifacts(filepath.Join(root, "linkdir"), os.Getegid()) == nil {
		t.Fatal("followed root link")
	}
	if handoffArtifacts(root, -1) == nil {
		t.Fatal("accepted missing group")
	}
}
