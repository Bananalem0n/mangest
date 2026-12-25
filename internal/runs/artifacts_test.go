package runs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// endedRun records a run of ping.yml on web-1 that has ended, through a
// stand-in Ansible that ends at once.
func endedRun(t *testing.T, f fixture) Run {
	t.Helper()
	g := holdAnsible(t)
	g.open(t, 0)
	run, err := f.svc.Start(context.Background(), f.request(t, "playbooks/ping.yml", "", local(1, "web-1")))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return waitEnd(t, f, run.ID)
}

// artifactsWith fills a run's artifacts folder with files, links that stay
// inside and links that lead out, and returns a folder outside it that
// holds a file named secret.txt.
func artifactsWith(t *testing.T, f fixture, id int64) string {
	t.Helper()
	dir := f.svc.ArtifactsDir(id)
	outside := t.TempDir()
	for name, content := range map[string]string{
		filepath.Join(dir, "report.txt"):        "the report\n",
		filepath.Join(dir, "sub", "inner.txt"):  "inner\n",
		filepath.Join(outside, "secret.txt"):    "secret\n",
		filepath.Join(f.svc.Dir(id), "up.txt"):  "beside the artifacts\n",
		filepath.Join(dir, "sub", "deeper.txt"): "deeper\n",
	} {
		if err := writeFile(name, content); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"link-in":        "report.txt",
		"sub/link-back":  "../report.txt",
		"link-sub":       "sub",
		"link-abs":       filepath.Join(outside, "secret.txt"),
		"link-up":        "../up.txt",
		"sub/link-up2":   "../../up.txt",
		"dir-out":        outside,
		"dangling":       "nothing-here.txt",
		"loop-a":         "loop-b",
		"loop-b":         "loop-a",
		"sub/link-abs-2": "/etc/hosts",
	} {
		if err := os.Symlink(target, filepath.Join(dir, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	return outside
}

func TestArtifactsListsFilesInsideOnly(t *testing.T) {
	f := newFixture(t)
	run := endedRun(t, f)
	artifactsWith(t, f, run.ID)
	list, err := f.svc.Artifacts(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, a := range list {
		paths = append(paths, a.Path)
		if a.ModifiedAt.IsZero() || a.ModifiedAt.Location().String() != "UTC" || a.ModifiedAt.Nanosecond() != 0 {
			t.Errorf("%s modified at %v, want a UTC time in whole seconds", a.Path, a.ModifiedAt)
		}
	}
	// Links to folders are not walked into: a file is listed under one
	// path only.
	want := []string{"link-in", "report.txt", "sub/deeper.txt", "sub/inner.txt", "sub/link-back"}
	if !slices.Equal(paths, want) {
		t.Errorf("listed %q, want %q", paths, want)
	}
	if list[1].Size != int64(len("the report\n")) {
		t.Errorf("report.txt size %d", list[1].Size)
	}
}

func TestArtifactsOfARunWithNoFolder(t *testing.T) {
	f := newFixture(t)
	run := endedRun(t, f)
	if err := os.RemoveAll(f.svc.ArtifactsDir(run.ID)); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.Artifacts(context.Background(), run.ID)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("Artifacts: %v, %v, want an empty list", list, err)
	}
	if _, _, err := f.svc.OpenArtifact(context.Background(), run.ID, "report.txt"); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("OpenArtifact: %v, want ErrArtifactNotFound", err)
	}
	// A playbook could put a link where the folder belongs: nothing in it
	// is listed, and every path in it leads out.
	if err := os.Symlink(t.TempDir(), f.svc.ArtifactsDir(run.ID)); err != nil {
		t.Fatal(err)
	}
	if list, err := f.svc.Artifacts(context.Background(), run.ID); err != nil || len(list) != 0 {
		t.Fatalf("Artifacts through a linked folder: %v, %v, want none", list, err)
	}
	if _, _, err := f.svc.OpenArtifact(context.Background(), run.ID, "report.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("OpenArtifact through a linked folder: %v, want ErrInvalidPath", err)
	}
}

// Acceptance: a download refuses "..", an absolute path, and a symbolic
// link inside artifacts that points outside it, each as ErrInvalidPath.
// The encoded ".." is the API's to decode; its test is there.
func TestOpenArtifactPaths(t *testing.T) {
	f := newFixture(t)
	run := endedRun(t, f)
	artifactsWith(t, f, run.ID)
	ctx := context.Background()
	for _, tc := range []struct {
		path string
		want error
		body string
	}{
		{"report.txt", nil, "the report\n"},
		{"sub/inner.txt", nil, "inner\n"},
		{"./report.txt", nil, "the report\n"},
		{"link-in", nil, "the report\n"},
		{"sub/link-back", nil, "the report\n"},
		{"link-sub/inner.txt", nil, "inner\n"},

		{"..", ErrInvalidPath, ""},
		{"../up.txt", ErrInvalidPath, ""},
		{"../../../../../../etc/hosts", ErrInvalidPath, ""},
		{"sub/../report.txt", ErrInvalidPath, ""},
		{"sub/../../up.txt", ErrInvalidPath, ""},
		{"/etc/hosts", ErrInvalidPath, ""},
		{"/" + filepath.ToSlash(f.svc.ArtifactsDir(run.ID)) + "/report.txt", ErrInvalidPath, ""},
		{"link-abs", ErrInvalidPath, ""},
		{"link-up", ErrInvalidPath, ""},
		{"sub/link-up2", ErrInvalidPath, ""},
		{"sub/link-abs-2", ErrInvalidPath, ""},
		{"dir-out/secret.txt", ErrInvalidPath, ""},
		{"report.txt\x00.png", ErrInvalidPath, ""},

		{"missing.txt", ErrArtifactNotFound, ""},
		{"sub", ErrArtifactNotFound, ""},
		{"", ErrArtifactNotFound, ""},
		{"sub/missing.txt", ErrArtifactNotFound, ""},
		{"report.txt/x", ErrArtifactNotFound, ""},
		{"dangling", ErrArtifactNotFound, ""},
		{"loop-a", ErrArtifactNotFound, ""},
	} {
		file, _, err := f.svc.OpenArtifact(ctx, run.ID, tc.path)
		if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
			t.Errorf("%q: %v, want %v", tc.path, err, tc.want)
		}
		if file == nil {
			continue
		}
		b, err := io.ReadAll(file)
		file.Close()
		if err != nil || string(b) != tc.body {
			t.Errorf("%q: read %q, %v, want %q", tc.path, b, err, tc.body)
		}
	}
	if _, _, err := f.svc.OpenArtifact(ctx, run.ID+1, "report.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run: %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Artifacts(ctx, run.ID+1); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run's list: %v, want ErrNotFound", err)
	}
}

func TestOutputIsTheLogSoFar(t *testing.T) {
	f := newFixture(t)
	run := endedRun(t, f)
	var b bytes.Buffer
	if err := f.svc.Output(context.Background(), run.ID, &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "PLAY RECAP") {
		t.Errorf("output %q lacks the recap", b.String())
	}
	if err := f.svc.Output(context.Background(), run.ID+1, &b); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run: %v, want ErrNotFound", err)
	}
}

// outsideFile makes a file outside every run, with content a test must
// never get back.
func outsideFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret.txt")
	if err := writeFile(p, "secret\n"); err != nil {
		t.Fatal(err)
	}
	return p
}

// replace puts a link to target, or a pipe when target is "", where name
// was.
func replace(t *testing.T, name, target string) {
	t.Helper()
	if err := os.RemoveAll(name); err != nil {
		t.Fatal(err)
	}
	var err error
	if target == "" {
		err = syscall.Mkfifo(name, 0o600)
	} else {
		err = os.Symlink(target, name)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// done fails the test when f does not return within a few seconds: an
// open of a pipe with no writer would block for ever.
func done(t *testing.T, what string, f func()) {
	t.Helper()
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		f()
	}()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked", what)
	}
}

// A run's output.log, or the run's folder, replaced by a link or a pipe is
// not read: not the file outside, and not by an open that waits.
func TestOutputIsNotReadThroughALinkOrAPipe(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		replace func(t *testing.T, f fixture, id int64)
	}{
		{"log linked outside", func(t *testing.T, f fixture, id int64) {
			replace(t, f.svc.OutputPath(id), outsideFile(t))
		}},
		{"log linked to a file beside it", func(t *testing.T, f fixture, id int64) {
			if err := writeFile(filepath.Join(f.svc.Dir(id), "other.log"), "secret\n"); err != nil {
				t.Fatal(err)
			}
			replace(t, f.svc.OutputPath(id), "other.log")
		}},
		{"log a pipe", func(t *testing.T, f fixture, id int64) {
			replace(t, f.svc.OutputPath(id), "")
		}},
		{"log a folder", func(t *testing.T, f fixture, id int64) {
			if err := os.Remove(f.svc.OutputPath(id)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(f.svc.OutputPath(id), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"run folder linked outside", func(t *testing.T, f fixture, id int64) {
			outside := filepath.Dir(outsideFile(t))
			if err := os.Rename(filepath.Join(outside, "secret.txt"), filepath.Join(outside, "output.log")); err != nil {
				t.Fatal(err)
			}
			replace(t, f.svc.Dir(id), outside)
		}},
		{"run folder a pipe", func(t *testing.T, f fixture, id int64) {
			replace(t, f.svc.Dir(id), "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			run := endedRun(t, f)
			tc.replace(t, f, run.ID)
			done(t, "OpenOutput", func() {
				var b bytes.Buffer
				err := f.svc.Output(ctx, run.ID, &b)
				if !errors.Is(err, ErrOutputUnreadable) || strings.Contains(b.String(), "secret") {
					t.Errorf("Output: %v, %q; want ErrOutputUnreadable and nothing read", err, b.String())
				}
			})
		})
	}

	// A run whose folder was never made has no output yet.
	f := newFixture(t)
	run := endedRun(t, f)
	if err := os.RemoveAll(f.svc.Dir(run.ID)); err != nil {
		t.Fatal(err)
	}
	if r, err := f.svc.OpenOutput(ctx, run.ID); r != nil || err != nil {
		t.Errorf("OpenOutput of a run with no folder: %v, %v; want none", r, err)
	}
}

// An artifacts folder, or a run's folder, replaced by a link is not looked
// into, and a pipe in the artifacts folder is neither listed nor opened.
func TestArtifactsAreNotReadThroughALinkOrAPipe(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		replace func(t *testing.T, f fixture, id int64)
		// open is OpenArtifact's error for report.txt.
		open error
	}{
		{"artifacts linked outside", func(t *testing.T, f fixture, id int64) {
			outside := filepath.Dir(outsideFile(t))
			if err := os.Rename(filepath.Join(outside, "secret.txt"), filepath.Join(outside, "report.txt")); err != nil {
				t.Fatal(err)
			}
			replace(t, f.svc.ArtifactsDir(id), outside)
		}, ErrInvalidPath},
		{"artifacts linked to a folder beside them", func(t *testing.T, f fixture, id int64) {
			beside := filepath.Join(f.svc.Dir(id), "beside")
			if err := writeFile(filepath.Join(beside, "report.txt"), "secret\n"); err != nil {
				t.Fatal(err)
			}
			replace(t, f.svc.ArtifactsDir(id), "beside")
		}, ErrInvalidPath},
		{"run folder linked outside", func(t *testing.T, f fixture, id int64) {
			outside := t.TempDir()
			if err := writeFile(filepath.Join(outside, "artifacts", "report.txt"), "secret\n"); err != nil {
				t.Fatal(err)
			}
			replace(t, f.svc.Dir(id), outside)
		}, ErrInvalidPath},
		{"artifacts a pipe", func(t *testing.T, f fixture, id int64) {
			replace(t, f.svc.ArtifactsDir(id), "")
		}, ErrArtifactNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			run := endedRun(t, f)
			tc.replace(t, f, run.ID)
			done(t, "Artifacts", func() {
				if list, err := f.svc.Artifacts(ctx, run.ID); err != nil || len(list) != 0 {
					t.Errorf("Artifacts: %v, %v; want none", list, err)
				}
				file, _, err := f.svc.OpenArtifact(ctx, run.ID, "report.txt")
				if file != nil {
					file.Close()
				}
				if !errors.Is(err, tc.open) {
					t.Errorf("OpenArtifact: %v, want %v", err, tc.open)
				}
			})
		})
	}

	t.Run("a pipe and a link to it", func(t *testing.T) {
		f := newFixture(t)
		run := endedRun(t, f)
		dir := f.svc.ArtifactsDir(run.ID)
		if err := writeFile(filepath.Join(dir, "report.txt"), "the report\n"); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("pipe", filepath.Join(dir, "link-pipe")); err != nil {
			t.Fatal(err)
		}
		done(t, "Artifacts", func() {
			list, err := f.svc.Artifacts(ctx, run.ID)
			if err != nil || len(list) != 1 || list[0].Path != "report.txt" {
				t.Errorf("Artifacts: %+v, %v; want report.txt only", list, err)
			}
			for _, name := range []string{"pipe", "link-pipe"} {
				file, _, err := f.svc.OpenArtifact(ctx, run.ID, name)
				if file != nil {
					file.Close()
				}
				if !errors.Is(err, ErrArtifactNotFound) {
					t.Errorf("OpenArtifact %s: %v, want ErrArtifactNotFound", name, err)
				}
			}
		})
	})
}

func TestListFilters(t *testing.T) {
	f := newFixture(t)
	g := holdAnsible(t)
	ctx := context.Background()
	start := func(code int, chosen ...int64) Run {
		t.Helper()
		req := f.request(t, "playbooks/ping.yml", "")
		for _, id := range chosen {
			req.Servers = append(req.Servers, local(id, fmt.Sprintf("web-%d", id)))
		}
		g.open(t, code)
		run, err := f.svc.Start(ctx, req)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		run = waitEnd(t, f, run.ID)
		g.close(t)
		return run
	}
	a := start(0, 1)
	b := start(2, 2, 1)
	c := start(0, 3)
	ids := func(list []Run) []int64 {
		out := []int64{}
		for _, r := range list {
			out = append(out, r.ID)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		f    Filter
		want []int64
	}{
		{"all, newest first", Filter{}, []int64{c.ID, b.ID, a.ID}},
		{"server 1", Filter{ServerID: 1}, []int64{b.ID, a.ID}},
		{"server 2", Filter{ServerID: 2}, []int64{b.ID}},
		{"failed", Filter{Status: StatusFailed}, []int64{b.ID}},
		{"server 1 and succeeded", Filter{ServerID: 1, Status: StatusSucceeded}, []int64{a.ID}},
		{"repository", Filter{RepositoryID: f.repo.ID}, []int64{c.ID, b.ID, a.ID}},
		{"another repository", Filter{RepositoryID: f.repo.ID + 1}, []int64{}},
		{"limit", Filter{Limit: 2}, []int64{c.ID, b.ID}},
	} {
		list, err := f.svc.List(ctx, tc.f)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := ids(list); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	list, err := f.svc.List(ctx, Filter{ServerID: 1})
	if err != nil {
		t.Fatal(err)
	}
	// A run listed by one of its servers still shows all of them, with
	// results in the order they were chosen.
	if !slices.Equal(list[0].ServerIDs, []int64{2, 1}) || len(list[0].Results) != 2 ||
		list[0].Results[0].ServerID != 2 {
		t.Errorf("run %d: servers %v, results %+v", list[0].ID, list[0].ServerIDs, list[0].Results)
	}
	if _, err := f.svc.List(ctx, Filter{Limit: MaxListLimit + 1}); err == nil {
		t.Error("a limit above the most was accepted")
	}
}
