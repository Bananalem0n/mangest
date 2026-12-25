package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mangest/internal/repos/repotest"
	"mangest/internal/runs"
)

// madeUpKey has the form of a private key block and nothing else: its
// lines are base64 of plain words, not a key.
const madeUpKey = "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
	"bWFkZSB1cCBmb3IgYSB0ZXN0LCBub3QgYSBrZXkgYXQgYWxsLCBsaW5lIG9uZQ==\n" +
	"bWFkZSB1cCBmb3IgYSB0ZXN0LCBub3QgYSBrZXkgYXQgYWxsLCBsaW5lIHR3bw==\n" +
	"-----END OPENSSH PRIVATE KEY-----\n"

// keyLeaks reports what of madeUpKey s holds: a line of it, or the start
// or end of one.
func keyLeaks(s string) []string {
	var found []string
	for line := range strings.Lines(madeUpKey) {
		line = strings.TrimSuffix(line, "\n")
		for _, part := range []string{line, line[:16], line[len(line)-16:]} {
			if strings.Contains(s, part) {
				found = append(found, part)
			}
		}
	}
	return found
}

// wantKeyHidden checks that what a sink holds has no part of the key and
// the stand-in line exactly once.
func wantKeyHidden(t *testing.T, sink, got string) {
	t.Helper()
	if leaks := keyLeaks(got); len(leaks) != 0 {
		t.Errorf("%s holds the key: %q", sink, leaks)
	}
	if n := strings.Count(got, runs.HiddenKeyLine); n != 1 {
		t.Errorf("%s holds %q %d times, want once: %q", sink, runs.HiddenKeyLine, n, got)
	}
}

// Acceptance: a playbook that prints a made-up key block, in two
// writes that split a line of it. Neither output.log, the text output nor
// the live output holds a line of the key, between the writes or after
// them, and each holds [private key hidden] once.
func TestOutputHidesAPrivateKey(t *testing.T) {
	a := newRunsAPI(t)
	before := "PLAY [Print a key] *****\n\nTASK [Print a made-up key] ***\nok: [this-machine] =>\n"
	printed := before + madeUpKey + "after the key\n\n" + recapThisMachine
	cut := strings.Index(printed, "LCBsaW5lIHR3bw") // inside the key's second line
	g := newGatedPlaybook(t, printed[:cut], printed[cut:])
	run := started(t, a.start(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1]}`))
	live := a.openLive(t, run.ID, true)
	textOutput := func() string {
		t.Helper()
		r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output?format=text", run.ID), "")
		if r.status != http.StatusOK {
			t.Fatalf("text output: %d %s", r.status, r.body)
		}
		return string(r.body)
	}

	g.open(t, 0)
	live.waitFor(t, strings.Count(before, "\n"))
	if got := a.outputLog(t, run.ID); got != before {
		t.Errorf("between the writes, output.log holds %q, want %q", got, before)
	}
	if got := textOutput(); got != before {
		t.Errorf("between the writes, the text output is %q, want %q", got, before)
	}

	g.open(t, 1)
	ended := a.wait(t, run.ID)
	if ended.Status != "succeeded" || len(ended.Results) != 1 {
		t.Errorf("run ended %s: %s %+v", ended.Status, ended.Message, ended.Results)
	}
	want := before + runs.HiddenKeyLine + "\nafter the key\n\n" + recapThisMachine
	log := a.outputLog(t, run.ID)
	if log != want {
		t.Errorf("output.log %q, want %q", log, want)
	}
	wantKeyHidden(t, "output.log", log)
	wantKeyHidden(t, "the text output", textOutput())
	live.wantLines(t, "live", logEvents(want), "succeeded")
	wantKeyHidden(t, "the live output", streamedText(t, live))
}

// keyPlaybook prints made-up-key.txt, beside it in files/, the way the
// form argument names: "lines" one quoted line each, as Ansible prints a
// list; "string" on one line, its line breaks written \n.
const keyPlaybook = `- name: Print a made-up key
  hosts: all
  gather_facts: false
  vars:
    made_up_key: "{{ lookup('ansible.builtin.file', 'made-up-key.txt') }}"
  tasks:
    - name: Print the key one line at a time
      ansible.builtin.debug:
        msg: "{{ made_up_key.splitlines() }}"
      when: form == 'lines'
    - name: Print the key as one value
      ansible.builtin.debug:
        msg: "{{ made_up_key }}"
      when: form == 'string'
`

// streamedText is the text of every line a stream sent, one to a line.
func streamedText(t *testing.T, live *liveStream) string {
	t.Helper()
	lines, _, _ := live.result(t)
	var streamed strings.Builder
	for _, l := range lines {
		var line struct{ Text string }
		if err := json.Unmarshal([]byte(l.Data), &line); err != nil {
			t.Fatal(err)
		}
		streamed.WriteString(line.Text + "\n")
	}
	return streamed.String()
}

// Acceptance: a real playbook, run by Ansible on this machine, that
// prints a made-up key block from a file in the repository. Neither
// output.log, the text output nor the live output holds a line of it, and
// each holds [private key hidden] once, in both forms Ansible prints it.
// TestOutputHidesAPrivateKey above fixes where the writes are cut.
func TestRealPlaybookHidesAPrivateKey(t *testing.T) {
	a := newRunsAPI(t)
	for name, content := range map[string]string{
		"playbooks/key.yml":               keyPlaybook,
		"playbooks/files/made-up-key.txt": madeUpKey,
	} {
		p := filepath.Join(a.source, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"add", "--", "playbooks/key.yml", "playbooks/files/made-up-key.txt"},
		{"commit", "--quiet", "--message", "print a made-up key"},
	} {
		if _, err := repotest.Run(a.source, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, form := range []string{"lines", "string"} {
		t.Run(form, func(t *testing.T) {
			run := started(t, a.start(t, fmt.Sprintf(`{"repository_id": 1, "playbook": "playbooks/key.yml", "server_ids": [1], "arguments": {"form": %q}}`, form)))
			live := a.openLive(t, run.ID, true)
			if ended := a.wait(t, run.ID); ended.Status != "succeeded" {
				t.Errorf("run ended %s: %s", ended.Status, ended.Message)
			}
			log := a.outputLog(t, run.ID)
			if !strings.Contains(log, "TASK [Print the key") || !strings.Contains(log, "this-machine") {
				t.Errorf("output.log is not the playbook's output: %q", log)
			}
			wantKeyHidden(t, "output.log", log)
			r := call(t, a.ts, "GET", fmt.Sprintf("/api/runs/%d/output?format=text", run.ID), "")
			if r.status != http.StatusOK {
				t.Fatalf("text output: %d %s", r.status, r.body)
			}
			wantKeyHidden(t, "the text output", string(r.body))
			live.wantLines(t, "live", logEvents(log), "succeeded")
			wantKeyHidden(t, "the live output", streamedText(t, live))
		})
	}
}
