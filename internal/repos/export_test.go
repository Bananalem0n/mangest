package repos

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"mangest/internal/repos/repotest"
)

// tree lists the files under dir with their mode and contents, and the
// target of each symbolic link.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case rel == ".":
		case d.IsDir():
			out[rel+"/"] = ""
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = "-> " + target
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = info.Mode().Perm().String() + " " + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func keys(m map[string]string) []string {
	var k []string
	for name := range m {
		k = append(k, name)
	}
	sort.Strings(k)
	return k
}

func TestExportWritesTheFilesAtACommit(t *testing.T) {
	f := newFixture(t, 0)
	// Built by hand: repotest.Source takes no folders, modes or links.
	src := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := repotest.Run(src, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	write("first.txt", "first\n", 0o644)
	write("playbooks/site.yml", "- hosts: all\n", 0o644)
	write("run.sh", "#!/bin/sh\n", 0o755)
	// git archive would leave first.txt out; the export must not.
	write(".gitattributes", "first.txt export-ignore\n", 0o644)
	if err := os.Symlink("playbooks/site.yml", filepath.Join(src, "link.yml")); err != nil {
		t.Fatal(err)
	}
	git("add", "--all")
	git("commit", "--quiet", "--message", "files")
	first := git("rev-parse", "HEAD")
	r := f.connect(t, input("ops", src, ""))
	checkoutBefore := tree(t, f.svc.CheckoutDir(r.ID))

	// The repository moves on; the export still gives the commit asked for.
	write("second.txt", "second\n", 0o644)
	git("add", "--", "second.txt")
	git("commit", "--quiet", "--message", "second")
	second := git("rev-parse", "HEAD")
	if _, err := f.svc.Sync(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	checkoutBefore["second.txt"] = "-rw-r--r-- second\n"

	parent := t.TempDir()
	dest := filepath.Join(parent, "src")
	if err := f.svc.Export(context.Background(), r.ID, first, dest); err != nil {
		t.Fatal(err)
	}
	got := tree(t, dest)
	want := map[string]string{
		"first.txt":          "-rw-r--r-- first\n",
		"playbooks/":         "",
		"playbooks/site.yml": "-rw-r--r-- - hosts: all\n",
		"run.sh":             "-rwxr-xr-x #!/bin/sh\n",
		"link.yml":           "-> playbooks/site.yml",
		".gitattributes":     "-rw-r--r-- first.txt export-ignore\n",
	}
	if strings.Join(keys(got), ",") != strings.Join(keys(want), ",") {
		t.Fatalf("exported %v, want %v", keys(got), keys(want))
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: %q, want %q", name, got[name], w)
		}
	}
	// Nothing else is left beside dest.
	if entries, _ := os.ReadDir(parent); len(entries) != 1 {
		t.Errorf("the parent holds %d entries, want only src", len(entries))
	}

	// Writing in the export changes nothing in mangest's checkout.
	if err := os.WriteFile(filepath.Join(dest, "playbooks", "written.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "first.txt"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if commit, _ := f.checkoutHead(t, r.ID); commit != second {
		t.Errorf("checkout at %s, want %s", commit, second)
	}
	after := tree(t, f.svc.CheckoutDir(r.ID))
	delete(after, ".git/")
	for name := range after {
		if strings.HasPrefix(name, ".git/") {
			delete(after, name)
		}
	}
	delete(checkoutBefore, ".git/")
	for name := range checkoutBefore {
		if strings.HasPrefix(name, ".git/") {
			delete(checkoutBefore, name)
		}
	}
	if strings.Join(keys(after), ",") != strings.Join(keys(checkoutBefore), ",") {
		t.Errorf("checkout files %v, want %v", keys(after), keys(checkoutBefore))
	}
}

func TestExportRefuses(t *testing.T) {
	f := newFixture(t, 0)
	src := repotest.NewSource(t, "main")
	r := f.connect(t, input("ops", src.Dir, ""))
	ctx := context.Background()
	dir := t.TempDir()

	if err := f.svc.Export(ctx, r.ID, strings.Repeat("0", 40), filepath.Join(dir, "a")); !errors.Is(err, ErrCommitMissing) {
		t.Errorf("unknown commit: %v, want ErrCommitMissing", err)
	}
	if err := f.svc.Export(ctx, r.ID+1, r.Commit, filepath.Join(dir, "b")); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown repository: %v, want ErrNotFound", err)
	}
	for _, bad := range []string{"HEAD", "main", r.Commit[:12], "--all", strings.ToUpper(r.Commit)} {
		if err := f.svc.Export(ctx, r.ID, bad, filepath.Join(dir, "c")); err == nil {
			t.Errorf("commit %q was taken", bad)
		}
	}
	if err := f.svc.Export(ctx, r.ID, r.Commit, "relative/src"); err == nil {
		t.Error("a relative destination was taken")
	}
	existing := filepath.Join(dir, "exists")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Export(ctx, r.ID, r.Commit, existing); err == nil {
		t.Error("an existing destination was written into")
	}

	if err := os.RemoveAll(f.svc.CheckoutDir(r.ID)); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Export(ctx, r.ID, r.Commit, filepath.Join(dir, "d")); !errors.Is(err, ErrCheckoutMissing) {
		t.Errorf("missing checkout: %v, want ErrCheckoutMissing", err)
	}
}
