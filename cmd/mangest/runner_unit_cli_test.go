package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	goldenData = "/var/lib/mangest/data"
	goldenBin  = "/opt/mangest/bin/mangest"
)

func runnerUnitOut(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"runner-unit"}, args...), &stdout, &stderr, noListen(t))
	return stdout.String(), stderr.String(), code
}

func TestRunnerUnitMatchesGolden(t *testing.T) {
	for print, golden := range map[string]string{
		"unit":   "runner-unit.service.golden",
		"polkit": "runner-unit.rules.golden",
	} {
		want, err := os.ReadFile(filepath.Join("testdata", golden))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ { // same input, same bytes
			out, errOut, code := runnerUnitOut(t, "--data", goldenData, "--bin", goldenBin, "--print", print)
			if code != 0 {
				t.Fatalf("--print %s: exit %d: %s", print, code, errOut)
			}
			if out != string(want) {
				t.Fatalf("--print %s differs from testdata/%s:\n%s", print, golden, out)
			}
		}
	}
}

func TestRunnerUnitSafetyProperties(t *testing.T) {
	unit, _, code := runnerUnitOut(t, "--data", "/srv/x/data", "--bin", "/usr/local/bin/m", "--print", "unit")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasSuffix(unit, "\n") {
		t.Error("unit has no trailing newline")
	}
	lines := strings.Split(unit, "\n")
	has := func(l string) bool {
		for _, x := range lines {
			if x == l {
				return true
			}
		}
		return false
	}
	for _, l := range lines {
		if (strings.HasPrefix(l, "User=") && l != "User=mg-run-%i") || strings.HasPrefix(l, "Group=") {
			t.Errorf("unit sets a fixed identity: %q", l)
		}
	}
	for _, l := range []string{"DynamicUser=yes", "User=mg-run-%i", "SupplementaryGroups=mangest-runs", "ExecStopPost=/usr/local/bin/m run-artifacts", "NoNewPrivileges=yes", "ProtectSystem=strict", "TemporaryFileSystem=/srv/x /etc/mangest /work:mode=0755", "ExecStart=/usr/local/bin/m run-exec /work/spec.json"} {
		if !has(l) {
			t.Errorf("unit lacks %q", l)
		}
	}
	if strings.Contains(unit, "/var/lib/mangest/data") || strings.Contains(unit, "/opt/mangest") {
		t.Error("unit still holds the example paths instead of --data and --bin")
	}
	n := strings.Count(strings.Replace(unit, "User=mg-run-%i", "", 1), "%i")
	if n == 0 || strings.Count(unit, "/srv/x/data/runs/%i/") != n {
		t.Errorf("%%i appears %d times, not all inside /srv/x/data/runs/%%i/", n)
	}

	rule, _, code := runnerUnitOut(t, "--data", "/srv/x/data", "--bin", "/usr/local/bin/m", "--print", "polkit")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, s := range []string{
		`action.id == "org.freedesktop.systemd1.manage-units"`,
		`subject.user == "mangest"`,
		`/^mangest-run@[0-9]+\.service$/.test(action.lookup("unit"))`,
		`["start", "stop", "reset-failed"].indexOf(action.lookup("verb")) >= 0`,
		"0.106 or later",
	} {
		if !strings.Contains(rule, s) {
			t.Errorf("rule lacks %s", s)
		}
	}
	if strings.Contains(rule, "Result.NO") || strings.Count(rule, "polkit.Result.YES") != 1 {
		t.Error("rule must return YES only in its one guarded branch and never NO")
	}
	verbLine := ""
	for _, l := range strings.Split(rule, "\n") {
		if strings.Contains(l, `action.lookup("verb")`) {
			verbLine = l
		}
	}
	verbs := regexp.MustCompile(`"([a-z-]+)"`).FindAllString(verbLine[:strings.Index(verbLine, "]")], -1)
	if strings.Join(verbs, ",") != `"start","stop","reset-failed"` {
		t.Errorf("rule allows verbs %v, want exactly start, stop, reset-failed", verbs)
	}
}

func TestRunnerUnitDefaultsBinToExecutable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil || !regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`).MatchString(exe) || filepath.Clean(exe) != exe {
		t.Skipf("test binary path %q cannot go in a unit", exe)
	}
	out, errOut, code := runnerUnitOut(t, "--data", goldenData, "--print", "unit")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "\nExecStart="+exe+" run-exec ") {
		t.Errorf("ExecStart does not use %s", exe)
	}
}

func TestRunnerUnitRejectsUnsafeInput(t *testing.T) {
	bad := map[string]string{
		"relative":  "var/lib/mangest",
		"dot":       "./data",
		"unclean":   "/var/lib/../mangest",
		"trailing":  "/var/lib/mangest/",
		"double":    "/var//lib",
		"root":      "/",
		"space":     "/var/lib/man gest",
		"dquote":    `/var/lib/"x`,
		"squote":    "/var/lib/'x",
		"percent":   "/var/lib/%i",
		"dollar":    "/var/lib/$HOME",
		"backslash": `/var/lib/a\b`,
		"newline":   "/var/lib/a\nExecStart=/bin/sh",
		"colon":     "/var/lib/a:/work/x",
		"empty":     "",
	}
	for name, p := range bad {
		for _, args := range [][]string{
			{"--data", p, "--bin", goldenBin, "--print", "unit"},
			{"--data", goldenData, "--bin", p, "--print", "polkit"},
		} {
			out, errOut, code := runnerUnitOut(t, args...)
			if code != 2 || out != "" || strings.Count(errOut, "\n") != 1 {
				t.Errorf("%s %s: exit %d, stdout %q, stderr %q; want exit 2, no stdout, one line", name, args[0], code, out, errOut)
			}
		}
	}
	for name, args := range map[string][]string{
		"no data": {"--bin", goldenBin, "--print", "unit"},
		// Its parent is /, which the unit would hide whole.
		"data in /": {"--data", "/data", "--bin", goldenBin, "--print", "unit"},
		"no print":  {"--data", goldenData, "--bin", goldenBin},
		"bad print": {"--data", goldenData, "--bin", goldenBin, "--print", "both"},
		"extra arg": {"--data", goldenData, "--bin", goldenBin, "--print", "unit", "x"},
		"bad flag":  {"--data", goldenData, "--install"},
	} {
		out, _, code := runnerUnitOut(t, args...)
		if code != 2 || out != "" {
			t.Errorf("%s: exit %d, stdout %q; want exit 2 and no stdout", name, code, out)
		}
	}
}
