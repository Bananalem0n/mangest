package tasks

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"mangest/internal/repos"
)

const goodEvidenceTaskFile = `name: Check SSH sign-in
summary: Verify SSH sign-in settings on each server.
playbook: playbooks/cis-check-sign-in.yml
changes_servers: false
timeout_seconds: 300
evidence:
  format: mangest.control-evidence/1
  check: cis-debian12-l1-sign-in
  revision: 1
  controls:
    - id: ssh-root-login-disabled
      title: Root sign-in over SSH is turned off
    - {id: ssh-empty-passwords-disabled, title: Empty passwords cannot sign in over SSH}
`

func TestReadWriteAndVersionEvidenceCatalog(t *testing.T) {
	d, err := ReadFile([]byte(goodEvidenceTaskFile))
	if err != nil {
		t.Fatalf("ReadFile good catalog: %v", err)
	}
	if d.Evidence == nil {
		t.Fatal("expected Evidence catalog, got nil")
	}
	if d.Evidence.Format != EvidenceFormat || d.Evidence.Check != "cis-debian12-l1-sign-in" || d.Evidence.Revision != 1 || len(d.Evidence.Controls) != 2 {
		t.Fatalf("unexpected catalog: %+v", d.Evidence)
	}
	if !d.Evidence.Has("ssh-root-login-disabled") || !d.Evidence.Has("ssh-empty-passwords-disabled") || d.Evidence.Has("missing") {
		t.Errorf("Has lookup mismatch on %+v", d.Evidence)
	}
	var nilCat *Catalog
	if nilCat.Has("ssh-root-login-disabled") {
		t.Error("nil catalog reported Has true")
	}

	written, err := WriteFile(d)
	if err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	again, err := ReadFile(written)
	if err != nil {
		t.Fatalf("ReadFile after WriteFile: %v\n%s", err, written)
	}
	if !reflect.DeepEqual(again, d) {
		t.Errorf("read-write-read mismatch:\ngot  %+v\nwant %+v\nfile:\n%s", again, d, written)
	}

	noEvidence, err := ReadFile([]byte("name: Plain\nplaybook: playbooks/ping.yml\n"))
	if err != nil {
		t.Fatalf("ReadFile without evidence: %v", err)
	}
	if noEvidence.Evidence != nil {
		t.Errorf("expected nil Evidence, got %+v", noEvidence.Evidence)
	}

	// Old stored task_versions rows have no "evidence" key in definition_json.
	oldJSON := `{"playbook":"playbooks/ping.yml","name":"Plain","summary":"","guidance":"","changes_servers":true,"timeout_seconds":1800,"fields":[]}`
	decodedOld, err := decodeDefinition(oldJSON)
	if err != nil {
		t.Fatalf("decode old definition: %v", err)
	}
	if decodedOld.Evidence != nil {
		t.Errorf("old definition decoded non-nil Evidence: %+v", decodedOld.Evidence)
	}

	encoded, err := d.encode()
	if err != nil {
		t.Fatalf("encode definition with evidence: %v", err)
	}
	decoded, err := decodeDefinition(encoded)
	if err != nil {
		t.Fatalf("decode definition with evidence: %v", err)
	}
	if !reflect.DeepEqual(decoded, d) {
		t.Errorf("encode/decode mismatch:\ngot  %+v\nwant %+v", decoded, d)
	}
	if !decoded.Evidence.Has("ssh-empty-passwords-disabled") {
		t.Error("decoded catalog lost Has index")
	}

	sameChanges, err := changesBetween(d, again)
	if err != nil {
		t.Fatalf("changesBetween identical: %v", err)
	}
	if len(sameChanges) != 0 {
		t.Errorf("identical catalog reported changes: %v", sameChanges)
	}

	edited := again
	editedControls := make([]CatalogControl, len(again.Evidence.Controls))
	copy(editedControls, again.Evidence.Controls)
	editedControls[1].Title = "Accounts without passwords cannot sign in over SSH"
	edited.Evidence = &Catalog{
		Format:   again.Evidence.Format,
		Check:    again.Evidence.Check,
		Revision: again.Evidence.Revision,
		Controls: editedControls,
	}
	changes, err := changesBetween(d, edited)
	if err != nil {
		t.Fatalf("changesBetween edited title: %v", err)
	}
	if _, ok := changes["evidence"]; !ok || len(changes) != 1 {
		t.Errorf("expected change on evidence only, got %v", changes)
	}
}

func TestEvidenceCatalogFileRefusals(t *testing.T) {
	id63 := "a" + strings.Repeat("b", 62)
	id64 := "a" + strings.Repeat("b", 63)
	title120 := strings.Repeat("t", 120)
	title121 := strings.Repeat("t", 121)

	edgeGood := fmt.Sprintf("name: Edge\nplaybook: playbooks/a.yml\nevidence:\n  format: %s\n  check: %s\n  revision: 1\n  controls:\n    - id: %s\n      title: \"  %s  \"\n",
		EvidenceFormat, id63, id63, title120)
	gotEdge, err := ReadFile([]byte(edgeGood))
	if err != nil {
		t.Fatalf("63-byte id and trimmed 120-byte title should pass: %v", err)
	}
	if gotEdge.Evidence.Controls[0].Title != title120 {
		t.Errorf("title was not trimmed to 120 bytes: len=%d", len(gotEdge.Evidence.Controls[0].Title))
	}

	cases := []struct {
		name string
		text string
		want string
	}{
		{
			name: "top level unknown key lists evidence",
			text: "name: x\nnope: y\nplaybook: p.yml\n",
			want: "timeout_seconds, fields and evidence",
		},
		{
			name: "unknown key inside evidence",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/1\n  check: c\n  revision: 1\n  extra: nope\n  controls:\n    - {id: a, title: A}\n",
			want: `Line 7: unknown key "extra" in evidence`,
		},
		{
			name: "unknown key inside control",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/1\n  check: c\n  revision: 1\n  controls:\n    - id: a\n      title: A\n      severity: high\n",
			want: `Line 10: unknown key "severity" in a control`,
		},
		{
			name: "wrong format",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/2\n  check: c\n  revision: 1\n  controls:\n    - {id: a, title: A}\n",
			want: "Line 4: format must be mangest.control-evidence/1.",
		},
		{
			name: "revision zero",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/1\n  check: c\n  revision: 0\n  controls:\n    - {id: a, title: A}\n",
			want: "Line 6: revision must be a whole number of 1 or higher.",
		},
		{
			name: "64 byte check id",
			text: fmt.Sprintf("name: x\nplaybook: p.yml\nevidence:\n  format: %s\n  check: %s\n  revision: 1\n  controls:\n    - {id: a, title: A}\n", EvidenceFormat, id64),
			want: "Line 5: check must be 1 to 63",
		},
		{
			name: "64 byte control id",
			text: fmt.Sprintf("name: x\nplaybook: p.yml\nevidence:\n  format: %s\n  check: c\n  revision: 1\n  controls:\n    - id: %s\n      title: A\n", EvidenceFormat, id64),
			want: "Line 8: id must be 1 to 63",
		},
		{
			name: "121 byte control title",
			text: fmt.Sprintf("name: x\nplaybook: p.yml\nevidence:\n  format: %s\n  check: c\n  revision: 1\n  controls:\n    - id: a\n      title: %s\n", EvidenceFormat, title121),
			want: "Line 9: title may be at most 120 bytes.",
		},
		{
			name: "duplicate control id",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/1\n  check: c\n  revision: 1\n  controls:\n    - {id: same, title: First}\n    - {id: same, title: Second}\n",
			want: "Line 9: The catalog already has a control with id same.",
		},
		{
			name: "empty controls list",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/1\n  check: c\n  revision: 1\n  controls: []\n",
			want: "Line 7: controls must list from 1 to 5000 controls.",
		},
		{
			name: "control character in title",
			text: "name: x\nplaybook: p.yml\nevidence:\n  format: mangest.control-evidence/1\n  check: c\n  revision: 1\n  controls:\n    - id: a\n      title: \"line1\\nline2\"\n",
			want: "no control characters",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadFile([]byte(tc.text))
			var fe *FileError
			if !errors.As(err, &fe) || !strings.Contains(fe.Message, tc.want) {
				t.Errorf("got %v, want *FileError containing %q", err, tc.want)
			}
		})
	}
}

func TestCatalogLimitsAndFieldErrorPaths(t *testing.T) {
	makeControls := func(n int) []CatalogControl {
		out := make([]CatalogControl, n)
		for i := range out {
			out[i] = CatalogControl{
				ID:    fmt.Sprintf("c-%d", i),
				Title: fmt.Sprintf("Control %d", i),
			}
		}
		return out
	}

	base := Definition{
		Playbook:       "playbooks/check.yml",
		Name:           "Large check",
		TimeoutSeconds: 60,
		Evidence: &Catalog{
			Format:   EvidenceFormat,
			Check:    "large-pack",
			Revision: 1,
			Controls: makeControls(5000),
		},
	}
	checked, ferr := base.Check()
	if ferr != nil {
		t.Fatalf("5000 controls should pass: %v", ferr)
	}
	if !checked.Evidence.Has("c-0") || !checked.Evidence.Has("c-4999") || checked.Evidence.Has("c-5000") {
		t.Error("Has lookup failed on 5000-control catalog")
	}

	tooMany := base
	tooMany.Evidence = &Catalog{
		Format:   EvidenceFormat,
		Check:    "large-pack",
		Revision: 1,
		Controls: makeControls(5001),
	}
	if _, ferr := tooMany.Check(); ferr == nil || ferr.Field != "evidence.controls" {
		t.Errorf("5001 controls: got %v, want FieldError on evidence.controls", ferr)
	}

	badFourth := makeControls(5)
	badFourth[3].ID = "-bad"
	_, ferr = (&Catalog{
		Format:   EvidenceFormat,
		Check:    "pack",
		Revision: 1,
		Controls: badFourth,
	}).Validate()
	if ferr == nil || ferr.Field != "evidence.controls.3.id" {
		t.Errorf("bad 4th control id: got %v, want Field evidence.controls.3.id", ferr)
	}

	badTitle := makeControls(2)
	badTitle[1].Title = "bad\xffutf8"
	_, ferr = (&Catalog{
		Format:   EvidenceFormat,
		Check:    "pack",
		Revision: 1,
		Controls: badTitle,
	}).Validate()
	if ferr == nil || ferr.Field != "evidence.controls.1.title" {
		t.Errorf("bad UTF-8 title: got %v, want Field evidence.controls.1.title", ferr)
	}
}

func TestSyncFilesCarriesEvidenceCatalog(t *testing.T) {
	f := newFixture(t)
	sc := scanWith("playbooks/a.yml")
	content := strings.Replace(goodEvidenceTaskFile, "playbooks/cis-check-sign-in.yml", "playbooks/a.yml", 1)

	ch, err := f.svc.SyncFiles(f.ctx, 1, f.repo, testCommit, sc, []repos.TreeFile{{Path: ".mangest/tasks/cis-sign-in.yml", Regular: true, Size: int64(len(content)), Content: []byte(content)}})
	if err != nil {
		t.Fatalf("first SyncFiles: %v", err)
	}
	if len(ch.Added) != 1 || ch.Added[0] != "cis-sign-in" {
		t.Fatalf("added %+v", ch)
	}

	// Second sync with identical content must not create version 2.
	ch, err = f.svc.SyncFiles(f.ctx, 1, f.repo, testCommit, sc, []repos.TreeFile{{Path: ".mangest/tasks/cis-sign-in.yml", Regular: true, Size: int64(len(content)), Content: []byte(content)}})
	if err != nil {
		t.Fatalf("second SyncFiles: %v", err)
	}
	if len(ch.Updated) != 0 {
		t.Fatalf("unchanged evidence catalog created a version: %+v", ch)
	}

	// Changing a control title creates version 2.
	updatedContent := strings.Replace(content, "Root sign-in over SSH is turned off", "Root SSH sign-in is off", 1)
	ch, err = f.svc.SyncFiles(f.ctx, 1, f.repo, testCommit, sc, []repos.TreeFile{{Path: ".mangest/tasks/cis-sign-in.yml", Regular: true, Size: int64(len(updatedContent)), Content: []byte(updatedContent)}})
	if err != nil {
		t.Fatalf("updated SyncFiles: %v", err)
	}
	if len(ch.Updated) != 1 || ch.Updated[0] != "cis-sign-in" {
		t.Fatalf("expected updated cis-sign-in, got %+v", ch)
	}

	// A bad evidence block records a task file error and keeps version 2 intact.
	brokenContent := strings.Replace(updatedContent, "revision: 1", "revision: 0", 1)
	ch, err = f.svc.SyncFiles(f.ctx, 1, f.repo, testCommit, sc, []repos.TreeFile{{Path: ".mangest/tasks/cis-sign-in.yml", Regular: true, Size: int64(len(brokenContent)), Content: []byte(brokenContent)}})
	if err != nil {
		t.Fatalf("broken SyncFiles: %v", err)
	}
	if len(ch.Unreadable) != 1 {
		t.Fatalf("expected unreadable file, got %+v", ch)
	}
	list, err := f.svc.List(f.ctx, 1, Filter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("List: %v %+v", err, list)
	}
	if list[0].Version != 2 || list[0].SourceError == "" || list[0].Evidence == nil || list[0].Evidence.Controls[0].Title != "Root SSH sign-in is off" {
		t.Errorf("kept version mismatch after bad evidence block: %+v, evidence=%+v", list[0], list[0].Evidence)
	}
}
