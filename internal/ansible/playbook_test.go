package ansible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

// syncBuffer is an output a test reads while Ansible may still write to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPlaybookArgs(t *testing.T) {
	call := PlaybookCall{Playbook: "-odd.yml", Inventory: "/run/inventory.json", ExtraVars: "/run/a b/args.json"}
	want := []string{"--inventory", "/run/inventory.json", "--extra-vars", "@/run/a b/args.json", "--", "-odd.yml"}
	if got := call.args(); !slices.Equal(got, want) {
		t.Errorf("args %q, want %q", got, want)
	}
	call.Check = true
	call.Tags = []string{"web", "-db"}
	call.SkipTags = []string{"slow"}
	want = []string{"--inventory", "/run/inventory.json", "--extra-vars", "@/run/a b/args.json",
		"--check", "--tags=web,-db", "--skip-tags=slow", "--", "-odd.yml"}
	if got := call.args(); !slices.Equal(got, want) {
		t.Errorf("a dry run: args %q, want %q", got, want)
	}
	// Acceptance: --diff only when asked for, in a dry run too.
	call.Diff = true
	want = []string{"--inventory", "/run/inventory.json", "--extra-vars", "@/run/a b/args.json",
		"--check", "--diff", "--tags=web,-db", "--skip-tags=slow", "--", "-odd.yml"}
	if got := call.args(); !slices.Equal(got, want) {
		t.Errorf("a dry run with diffs: args %q, want %q", got, want)
	}
	call.Check = false
	want = []string{"--inventory", "/run/inventory.json", "--extra-vars", "@/run/a b/args.json",
		"--diff", "--tags=web,-db", "--skip-tags=slow", "--", "-odd.yml"}
	if got := call.args(); !slices.Equal(got, want) {
		t.Errorf("a run with diffs: args %q, want %q", got, want)
	}
}

func TestPlaybookEnv(t *testing.T) {
	env, err := PlaybookCall{}.env()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ANSIBLE_STDOUT_CALLBACK=ansible.builtin.default", "ANSIBLE_NOCOLOR=1", "ANSIBLE_FORCE_COLOR=0",
		"ANSIBLE_HOST_KEY_CHECKING=True", "ANSIBLE_INVENTORY_ENABLED=yaml", "ANSIBLE_HOST_PATTERN_MISMATCH=warning",
		// RealTasks reads the banners these make.
		"ANSIBLE_CHECK_MODE_MARKERS=True", "ANSIBLE_DISPLAY_ARGS_TO_STDOUT=False", "ANSIBLE_DISPLAY_OK_HOSTS=True",
		"ANSIBLE_DISPLAY_SKIPPED_HOSTS=True", "ANSIBLE_NOCOWS=True",
		// A repository's ansible.cfg cannot turn diffs on.
		"ANSIBLE_DIFF_ALWAYS=False",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s: %q", want, env)
		}
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "ANSIBLE_CONFIG=") || strings.HasPrefix(kv, "ANSIBLE_SSH_ARGS=") || strings.HasPrefix(kv, "ANSIBLE_BECOME=") {
			t.Errorf("env has %s without a config, an ssh host or a reason", kv)
		}
	}

	env, err = PlaybookCall{Config: "/run/src/ansible.cfg", SSH: true, KnownHostsFile: "/data/known_hosts"}.env()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(env, "ANSIBLE_CONFIG=/run/src/ansible.cfg") {
		t.Errorf("env does not name the repository's ansible.cfg: %q", env)
	}
	ssh, _ := SSHArgs("/data/known_hosts")
	if !slices.Contains(env, "ANSIBLE_SSH_ARGS="+ssh) {
		t.Errorf("env lacks the ssh options: %q", env)
	}

	if _, err := (PlaybookCall{SSH: true, KnownHostsFile: "relative/known_hosts"}).env(); err == nil {
		t.Error("a relative known-hosts path was taken for an ssh run")
	}
}

// The stand-in reports how it was started, and prints to standard output
// and standard error in turn, so the test sees one stream in order.
func TestStartPlaybookStartsAloneWithMergedOutput(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(t.TempDir(), "report")
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
if [ -t 0 ]; then t=yes; else t=no; fi
n=$(cat | wc -c | tr -d ' ')
if (: </dev/tty) 2>/dev/null; then tty=yes; else tty=no; fi
{
  echo "stdin_terminal=$t"
  echo "stdin_bytes=$n"
  echo "dev_tty=$tty"
  echo "pwd=$(pwd -P)"
  echo "pgid=$(ps -o pgid= -p $$ | tr -d ' ')"
  echo "pid=$$"
  echo "callback=$ANSIBLE_STDOUT_CALLBACK"
  echo "unbuffered=$PYTHONUNBUFFERED"
} > `+ansibletest.Quote(report)+`
echo one
echo two >&2
echo three
printf 'cut'
exit 3
`)
	var out syncBuffer
	p, err := StartPlaybook(context.Background(), PlaybookCall{
		Dir: dir, Playbook: "site.yml", Inventory: "/i.json", ExtraVars: "/a.json",
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	code, err := p.Wait()
	if err != nil || code != 3 {
		t.Fatalf("Wait = %d, %v; want 3, nil", code, err)
	}
	if got, want := out.String(), "one\ntwo\nthree\ncut"; got != want {
		t.Errorf("output %q, want %q", got, want)
	}
	b, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	realDir, _ := filepath.EvalSymlinks(dir)
	for _, want := range []string{"stdin_terminal=no\n", "stdin_bytes=0\n", "dev_tty=no\n",
		"pwd=" + realDir + "\n", "callback=ansible.builtin.default\n", "unbuffered=1\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
	var pid, pgid string
	for _, l := range strings.Split(got, "\n") {
		if v, ok := strings.CutPrefix(l, "pid="); ok {
			pid = v
		}
		if v, ok := strings.CutPrefix(l, "pgid="); ok {
			pgid = v
		}
	}
	if pid == "" || pid != pgid {
		t.Errorf("ansible-playbook is not the leader of its own process group: pid %q, pgid %q", pid, pgid)
	}
}

func TestStartPlaybookWithoutAnsible(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := StartPlaybook(context.Background(), PlaybookCall{Dir: t.TempDir(), Playbook: "x.yml"}, &syncBuffer{})
	if !errors.Is(err, ErrPlaybookNotInstalled) {
		t.Errorf("StartPlaybook: %v, want ErrPlaybookNotInstalled", err)
	}
	if _, err := PlaybookVersion(context.Background(), t.TempDir()); !errors.Is(err, ErrPlaybookNotInstalled) {
		t.Errorf("PlaybookVersion: %v, want ErrPlaybookNotInstalled", err)
	}
}

func TestStartPlaybookStopsTheGroupWhenTheContextEnds(t *testing.T) {
	child := filepath.Join(t.TempDir(), "child")
	ansibletest.StandIn(t, "ansible-playbook", `#!/bin/sh
sleep 600 &
echo $! > `+ansibletest.Quote(child)+`
echo started
wait
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out syncBuffer
	p, err := StartPlaybook(ctx, PlaybookCall{Dir: t.TempDir(), Playbook: "x.yml"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out.String(), "started\n") {
		if time.Now().After(deadline) {
			t.Fatal("the stand-in did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	code, err := p.Wait()
	if err != nil || code != -1 {
		t.Errorf("Wait = %d, %v; want -1, nil", code, err)
	}
	b, err := os.ReadFile(child)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := json.Unmarshal(bytes.TrimSpace(b), &pid); err != nil {
		t.Fatalf("child pid %q: %v", b, err)
	}
	if !processGone(pid, 5*time.Second) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the stand-in's child %d is still running", pid)
	}
}

func TestParsePlaybookVersion(t *testing.T) {
	for out, want := range map[string]string{
		"ansible-playbook [core 2.21.4]\n  config file = None\n": "2.21.4",
		"ansible-playbook 2.9.27\n  config file = None\n":        "2.9.27",
		"something else\n": "",
		"":                 "",
	} {
		if got := parsePlaybookVersion(out); got != want {
			t.Errorf("%q: %q, want %q", out, got, want)
		}
	}
}

func TestExtraVarsMarksEveryStringUnsafe(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"s": "{{ x }}", "n": 12345678901234567890, "f": 1.5, "b": true, "z": null,
		"l": ["a", 1, {"k": "v"}], "m": {"{{ key }}": "w"}}`))
	dec.UseNumber()
	var vars map[string]any
	if err := dec.Decode(&vars); err != nil {
		t.Fatal(err)
	}
	b, err := ExtraVars(vars)
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal([]byte(`{"s": {"__ansible_unsafe": "{{ x }}"}, "n": 12345678901234567890, "f": 1.5, "b": true, "z": null,
		"l": [{"__ansible_unsafe": "a"}, 1, {"k": {"__ansible_unsafe": "v"}}], "m": {"{{ key }}": {"__ansible_unsafe": "w"}}}`), &want); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("extra vars\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	if !strings.Contains(string(b), "12345678901234567890") {
		t.Errorf("a large number was not passed on exactly: %s", b)
	}
}

// nested returns depth lists, one inside the next, around v.
func nested(depth int, v any) any {
	for range depth {
		v = []any{v}
	}
	return v
}

func decodeVars(t *testing.T, text string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var vars map[string]any
	if err := dec.Decode(&vars); err != nil {
		t.Fatal(err)
	}
	return vars
}

// Values Ansible would change, or would read as YAML with every string a
// template, are refused; values just inside each limit are not.
func TestCheckExtraVars(t *testing.T) {
	digits := func(n int) json.Number { return json.Number(strings.Repeat("9", n)) }
	for _, tc := range []struct {
		name string
		vars map[string]any
		ok   bool
	}{
		{"ordinary", decodeVars(t, `{"s": "{{ x }}", "o": {"_ansible_unsafe": 1, "ansible_x": "y", "__ansible": 2, "__ansible_other": 3}, "l": [{}, []]}`), true},
		{"like a marker", decodeVars(t, `{"__ansible_other": "x", "o": {"__Ansible_unsafe": 1, "__ansible_unsafe ": 2}}`), true},
		{"marker key in an object", decodeVars(t, `{"o": {"k": [{"__ansible_unsafe": "x"}]}}`), false},
		{"vault key", decodeVars(t, `{"o": {"__ansible_vault": "x", "other": 1}}`), false},
		{"type key", decodeVars(t, `{"o": {"__ansible_type": "x"}}`), false},
		{"marker name", decodeVars(t, `{"__ansible_unsafe": "x"}`), false},
		{"nested to the limit", map[string]any{"deep": nested(MaxVarsDepth, "x")}, true},
		{"nested past the limit", map[string]any{"deep": nested(MaxVarsDepth+1, "x")}, false},
		{"objects past the limit", decodeVars(t, strings.Repeat(`{"k":`, MaxVarsDepth+2)+"1"+strings.Repeat("}", MaxVarsDepth+2)), false},
		{"longest integer that fits a float", map[string]any{"n": digits(308)}, true},
		{"negative, the same", map[string]any{"n": "-" + digits(308)}, true},
		// Acceptance: a number that does not fit a 64-bit float is
		// refused; 1e308 is not.
		{"largest float", map[string]any{"n": json.Number("1.7976931348623157e308")}, true},
		{"1e308", map[string]any{"n": json.Number("1e308")}, true},
		{"1e400", map[string]any{"n": json.Number("1e400")}, false},
		{"-1E400 in a list", map[string]any{"l": []any{json.Number("1"), json.Number("-1E400")}}, false},
		{"past the largest float", map[string]any{"n": json.Number("1.7976931348623159e308")}, false},
		{"an integer past the largest float", map[string]any{"n": digits(309)}, false},
		{"too small, so 0", map[string]any{"n": json.Number("1e-400")}, true},
		{"integer too long", map[string]any{"n": digits(maxIntegerDigits + 1)}, false},
		{"long number with a fraction", map[string]any{"n": digits(maxIntegerDigits+1) + ".5"}, false},
	} {
		err := CheckExtraVars(tc.vars)
		if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrUnreadableVars) {
			t.Errorf("%s: CheckExtraVars = %v, want ok %v", tc.name, err, tc.ok)
		}
		if _, err := ExtraVars(tc.vars); tc.ok != (err == nil) {
			t.Errorf("%s: ExtraVars = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

func legacyVaultRefusal(core, key string, code int, err error, output string) bool {
	if core != "2.16.3" || key != "__ansible_vault" || code != 2 || err != nil {
		return false
	}
	const refusal = `fatal: [this-machine]: FAILED! => {"msg": "input is not vault encrypted data. "}`
	return strings.Count(output, "fatal: ") == 1 && slices.Contains(strings.Split(output, "\n"), refusal)
}

func TestLegacyVaultRefusal(t *testing.T) {
	const vault = "__ansible_vault"
	const fatal = `fatal: [this-machine]: FAILED! => {"msg": "input is not vault encrypted data. "}`
	const unrelated = `fatal: [this-machine]: FAILED! => {"msg": "permission denied"}`
	for _, tc := range []struct {
		name, core, key string
		code            int
		err             error
		output          string
		want            bool
	}{
		{"legacy vault", "2.16.3", vault, 2, nil, "\n" + fatal + "\n\nPLAY RECAP", true},
		{"current core", "2.21.4", vault, 2, nil, fatal, false},
		{"unknown core", "", vault, 2, nil, fatal, false},
		{"unsafe", "2.16.3", "__ansible_unsafe", 2, nil, fatal, false},
		{"type", "2.16.3", "__ansible_type", 2, nil, fatal, false},
		{"success", "2.16.3", vault, 0, nil, fatal, false},
		{"other exit", "2.16.3", vault, 4, nil, fatal, false},
		{"wait error", "2.16.3", vault, 2, context.Canceled, fatal, false},
		{"other failure", "2.16.3", vault, 2, nil, unrelated, false},
		{"extra failure", "2.16.3", vault, 2, nil, fatal + "\n" + unrelated, false},
		{"quoted failure", "2.16.3", vault, 2, nil, "debug: " + fatal, false},
		{"other host", "2.16.3", vault, 2, nil, strings.Replace(fatal, "this-machine", "other", 1), false},
	} {
		if got := legacyVaultRefusal(tc.core, tc.key, tc.code, tc.err, tc.output); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// readBack runs a real ansible-playbook on this machine with vars, written
// by encode, as its extra-vars file, and returns the values value and deep
// as the playbook saw them, as JSON. Only the unchecked vault probe may
// return nil instead, when core 2.16.3 rejects the object before copying it.
func readBack(t *testing.T, vars map[string]any, encode func(map[string]any) ([]byte, error), uncheckedKey string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, err := encode(vars)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Inventory([]Host{{Name: "this-machine", Connection: ConnectionLocal}})
	if err != nil {
		t.Fatal(err)
	}
	write("site.yml", []byte(`- hosts: all
  gather_facts: false
  tasks:
    - ansible.builtin.copy:
        content: "{{ {'value': value, 'deep': deep | default(none)} | to_json }}"
        dest: "{{ playbook_dir }}/got.json"
`))
	call := PlaybookCall{Dir: dir, Playbook: "site.yml",
		Inventory: write("inventory.json", inv), ExtraVars: write("args.json", b)}
	var out syncBuffer
	p, err := StartPlaybook(context.Background(), call, &out)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := p.Wait(); err != nil || code != 0 {
		if uncheckedKey == "__ansible_vault" {
			core, versionErr := PlaybookVersion(context.Background(), dir)
			if versionErr == nil && legacyVaultRefusal(core, uncheckedKey, code, err, out.String()) {
				t.Logf("core %s rejected the unchecked vault object", core)
				return nil
			}
		}
		t.Fatalf("Wait = %d, %v\n%s", code, err, out.String())
	}
	gotText, err := os.ReadFile(filepath.Join(dir, "got.json"))
	if err != nil {
		t.Fatal(err)
	}
	return decodeVars(t, string(gotText))
}

// A real ansible-playbook reads every value ExtraVars writes back as given:
// objects with keys and strings that look like templates, keys that are
// near Ansible's markers, lists, numbers, true, false, null, and nesting
// to the limit. Nothing is evaluated.
func TestExtraVarsReachAnsibleAsGiven(t *testing.T) {
	needAnsible(t, "ansible-playbook")
	given := `{"value": {"{{ 6 * 7 }}": "{{ lookup('pipe', 'echo evaluated') }}", "_ansible_unsafe": "near",
		"__ansible_other": {"__ansible": "near too", "k": "{{ 6 * 7 }}"}, "list": ["{% raw %}a", 1, -2.5, true, false, null, {}, [], {"k": "{{ 1 + 1 }}"}],
		"big": 123456789012345678901234567890, "text": "héllo ✓ \"quoted\" \\ back"},
		"deep": ` + strings.Repeat("[", MaxVarsDepth) + `"{{ 7 * 6 }}"` + strings.Repeat("]", MaxVarsDepth) + `}`
	vars := decodeVars(t, given)
	if got := readBack(t, vars, ExtraVars, ""); !reflect.DeepEqual(got, vars) {
		t.Errorf("the playbook got\n%v\nwant\n%s", got, given)
	}
}

func wantUncheckedRoundTrip(core, key string) bool {
	return core == "2.16.3" && key == "__ansible_type"
}

func TestUncheckedMarkerRoundTripExpectation(t *testing.T) {
	for _, tc := range []struct {
		core, key string
		want      bool
	}{
		{"2.16.3", "__ansible_type", true},
		{"2.16.3", "__ansible_unsafe", false},
		{"2.16.3", "__ansible_vault", false},
		{"2.16.4", "__ansible_type", false},
		{"2.21.4", "__ansible_type", false},
		{"", "__ansible_type", false},
	} {
		if got := wantUncheckedRoundTrip(tc.core, tc.key); got != tc.want {
			t.Errorf("core %q, %s: round trip = %v, want %v", tc.core, tc.key, got, tc.want)
		}
	}
}

// The API refuses all three keys regardless of the installed decoder.
// Only the demonstration bypasses validation to observe that decoder.
func TestMarkerKeysDoNotReachAnsibleAsGiven(t *testing.T) {
	core, err := PlaybookVersion(context.Background(), t.TempDir())
	if err != nil {
		t.Errorf("PlaybookVersion: %v", err)
	}
	unchecked := func(vars map[string]any) ([]byte, error) { return json.Marshal(unsafeStrings(vars)) }
	for _, key := range []string{"__ansible_unsafe", "__ansible_vault", "__ansible_type"} {
		t.Run(key, func(t *testing.T) {
			vars := decodeVars(t, `{"value": {"`+key+`": "x", "plain": "{{ 7 * 6 }}"}}`)
			if err := CheckExtraVars(vars); !errors.Is(err, ErrUnreadableVars) {
				t.Errorf("CheckExtraVars = %v, want ErrUnreadableVars", err)
			}
			if b, err := ExtraVars(vars); !errors.Is(err, ErrUnreadableVars) || b != nil {
				t.Errorf("ExtraVars = %q, %v, want nil, ErrUnreadableVars", b, err)
			}
			needAnsible(t, "ansible-playbook")
			got := readBack(t, vars, unchecked, key)
			wantEqual := wantUncheckedRoundTrip(core, key)
			if reflect.DeepEqual(got["value"], vars["value"]) != wantEqual {
				t.Errorf("core %q, unchecked %s: want equality %v, got %v, input %v", core, key, wantEqual, got["value"], vars["value"])
			}
		})
	}
}

// A real ansible-playbook run against this machine: the extra vars reach
// the playbook, a template in one is printed as text, and the summary is
// read from the output.
func TestStartPlaybookRunsARealPlaybook(t *testing.T) {
	needAnsible(t, "ansible-playbook")
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	inv, err := Inventory([]Host{{Name: "this-machine", Connection: ConnectionLocal}})
	if err != nil {
		t.Fatal(err)
	}
	vars, err := ExtraVars(map[string]any{"greeting": "{{ 6 * 7 }}", "count": json.Number("3")})
	if err != nil {
		t.Fatal(err)
	}
	write("site.yml", []byte(`- hosts: all
  gather_facts: false
  tasks:
    - ansible.builtin.debug:
        msg: "greeting=[{{ greeting }}] count+1={{ count + 1 }}"
`))
	call := PlaybookCall{Dir: dir, Playbook: "site.yml",
		Inventory: write("inventory.json", inv), ExtraVars: write("args.json", vars)}
	var out syncBuffer
	p, err := StartPlaybook(context.Background(), call, &out)
	if err != nil {
		t.Fatal(err)
	}
	code, err := p.Wait()
	if err != nil || code != 0 {
		t.Fatalf("Wait = %d, %v\n%s", code, err, out.String())
	}
	text := out.String()
	if !strings.Contains(text, "greeting=[{{ 6 * 7 }}] count+1=4") {
		t.Errorf("the extra vars did not arrive as given:\n%s", text)
	}
	if strings.Contains(text, "\x1b[") {
		t.Errorf("output has colour codes:\n%q", text)
	}
	hosts, found := ParseRecap(text)
	if want := (Counts{OK: 1}); !found || hosts["this-machine"] != want {
		t.Errorf("summary %v %+v, want this-machine %+v\n%s", found, hosts, want, text)
	}
	v, err := PlaybookVersion(context.Background(), dir)
	if err != nil || v == "" {
		t.Errorf("PlaybookVersion = %q, %v", v, err)
	}
}
