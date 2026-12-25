package api

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Stage S3 (docs/api-execution.md, 8.1 and 8.2): the review compares
// the approved revision with the one asked for and with what is live, by
// path, key name and target field, never by value. What it could not
// compare must be accepted. Approve works the comparison out again and
// refuses a review whose comparison moved. Nothing a comparison says ever
// promotes newer content by itself.

// sectionFile finds path in the review's section of kind, or nil.
func sectionFile(rv obj, kind, path string) obj {
	for _, s := range rv["sections"].([]any) {
		sec := s.(obj)
		if sec["kind"] != kind {
			continue
		}
		for _, f := range sec["files"].([]any) {
			if f.(obj)["path"] == path {
				return f.(obj)
			}
		}
	}
	return nil
}

func strs(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// noSecrets fails when a review answer shows a value, a key path, an
// internal field or a 64-character hex string.
func noSecrets(t *testing.T, rv obj, values ...string) {
	t.Helper()
	body := jsonText(rv)
	for _, bad := range append([]string{"binding_key", "binding_json", "digest", "impact_key", "fingerprint\":", "ssh_key_path", "/k/", "$ANSIBLE_VAULT"}, values...) {
		if strings.Contains(body, bad) {
			t.Errorf("the review shows %q: %s", bad, body)
		}
	}
	for _, hex := range regexp.MustCompile(`[0-9a-f]{64}`).FindAllString(body, -1) {
		t.Errorf("the review shows a 64-character hex string %s", hex)
	}
}

// candidateAfter approves a nightly schedule at A, pushes files as B,
// starts it once (A runs, B waits) and returns the schedule, A's approval
// and B's candidate.
func (x *approvalAPI) candidateAfter(t *testing.T, files map[string]string) (int64, int64, int64) {
	t.Helper()
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	commitTo(t, x.pack, files)
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	return schID, appID, x.candidateOf(t, schID)
}

// 4C: code, variables and documentation changes, by path; variables by key
// name only; how the playbook reaches each; nothing unknown, so approving
// needs no acceptance.
func TestImpactReviewComparesTheCandidate(t *testing.T) {
	x := newApprovalAPI(t)
	_, appID, cand := x.candidateAfter(t, map[string]string{
		"playbooks/show-values.yml": markedPlaybook,
		"group_vars/all.yml":        "nginx_workers: 4\napi_token: s3cr3t-value-123\n",
		"README.md":                 "# changed\n",
	})
	rv := x.review(t, "protected", cand)
	if b, _ := rv["baseline"].(obj); b == nil || id(b["approval_id"]) != appID || b["in_force"] != true {
		t.Errorf("baseline = %v, want the approval in force", rv["baseline"])
	}
	cmp, _ := rv["comparison"].(obj)
	if cmp == nil || cmp["compared"] != true || !slices.Contains(strs(cmp["labels"]), "playbook_changed") || !strings.Contains(cmp["label_note"].(string), "guess") {
		t.Errorf("comparison = %v, want compared with the playbook_changed label and its note", cmp)
	}
	if f := sectionFile(rv, "code", "playbooks/show-values.yml"); f == nil || f["change"] != "modified" || f["reach"] != "playbook" {
		t.Errorf("code section: the playbook = %v", f)
	}
	gv := sectionFile(rv, "variables", "group_vars/all.yml")
	if gv == nil || gv["change"] != "added" || !slices.Equal(strs(gv["keys"].(obj)["added"]), []string{"api_token", "nginx_workers"}) {
		t.Errorf("variables section: group_vars/all.yml = %v", gv)
	}
	if f := sectionFile(rv, "documentation", "README.md"); f == nil || f["change"] != "modified" {
		t.Errorf("documentation section: README.md = %v", f)
	}
	if u := rv["unknown"].([]any); len(u) != 0 {
		t.Errorf("unknown = %v, want none", u)
	}
	// M10: the commit's author, as Git says, labelled as not checked.
	if a, _ := rv["candidate"].(obj)["author_from_git"].(obj); a == nil || a["name"] != "mangest test" || !strings.Contains(a["note"].(string), "not checked") {
		t.Errorf("author_from_git = %v, want the fixture's author, labelled not checked", rv["candidate"].(obj)["author_from_git"])
	}
	if !strings.Contains(rv["not_undone"].(string), "does not undo") || !strings.Contains(rv["not_evaluated"].(string), "did not run Ansible") {
		t.Errorf("review = %v, want the not-undone and not-evaluated sentences", rv)
	}
	noSecrets(t, rv, "s3cr3t-value-123", "nginx_workers: 4")
	x.actAs(t, "protected")
	x.want(t, "POST", x.approvePath(cand), approveBody(rv["review_token"].(string), false), http.StatusOK)
}

// 4C: an encrypted file is unknown: mangest can tell it changed, not what.
// Approve without accepting it decides nothing.
func TestImpactUnknownMustBeAccepted(t *testing.T) {
	x := newApprovalAPI(t)
	_, _, cand := x.candidateAfter(t, map[string]string{"group_vars/vault.yml": "$ANSIBLE_VAULT;1.1;AES256\n3131313131\n"})
	rv := x.review(t, "protected", cand)
	u := rv["unknown"].([]any)
	if len(u) != 1 || u[0].(obj)["what"] != "group_vars/vault.yml" || !strings.Contains(u[0].(obj)["why"].(string), "encrypted") {
		t.Fatalf("unknown = %v, want the encrypted file", u)
	}
	if f := sectionFile(rv, "variables", "group_vars/vault.yml"); f == nil || f["encrypted"] != true || f["keys"] != nil {
		t.Errorf("variables section: vault.yml = %v, want encrypted with no keys", f)
	}
	noSecrets(t, rv, "3131313131")
	tok := rv["review_token"].(string)
	x.actAs(t, "protected")
	x.refused(t, "POST", x.approvePath(cand), approveBody(tok, false), http.StatusConflict, "review_unknown_not_accepted")
	if a := x.approval(t, cand); a["status"] != "pending" {
		t.Errorf("after an unaccepted unknown: %v, want pending", a["status"])
	}
	x.want(t, "POST", x.approvePath(cand), approveBody(tok, true), http.StatusOK)
}

// Owner 4C: a change mangest guesses is documentation only is labelled so,
// and is still a candidate that only a person's approval puts in force; the
// schedule keeps running the approved revision. No auto adoption.
func TestImpactDocumentationOnlyIsNeverAdopted(t *testing.T) {
	x := newApprovalAPI(t)
	schID, commitA := x.verifiedAtA(t)
	commitTo(t, x.pack, map[string]string{"README.md": "# only the readme\n"})
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	for i := 0; i < 2; i++ {
		x.due(t, schID)
		x.waitAll(t)
	}
	cand := x.candidateOf(t, schID)
	rv := x.review(t, "protected", cand)
	if !slices.Equal(strs(rv["comparison"].(obj)["labels"]), []string{"documentation_only"}) {
		t.Errorf("labels = %v, want documentation_only", rv["comparison"].(obj)["labels"])
	}
	if n := x.count(t, `SELECT count(*) FROM runs WHERE commit_hash <> ?`, commitA); n != 0 {
		t.Errorf("%d runs not of the approved commit", n)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'task.schedule_promoted'`); n != 0 {
		t.Errorf("%d promotions without anyone's approval", n)
	}
	if a := x.approval(t, cand); a["status"] != "pending" {
		t.Errorf("candidate = %v, want still pending", a["status"])
	}
}

// M8 and S3: a sync that changes nothing the comparison shows keeps a review
// good, and says Git has newer commits that do not change what runs; a
// comparison that moved (here the approved revision's files went missing)
// is review_stale with a fresh token, and the fresh review says what it
// could not compare.
func TestImpactStaleWhenTheComparisonMoves(t *testing.T) {
	x := newApprovalAPI(t)
	_, appID, cand := x.candidateAfter(t, map[string]string{"playbooks/show-values.yml": markedPlaybook})
	tok := x.review(t, "protected", cand)["review_token"].(string)
	commitTo(t, x.pack, map[string]string{"NOTES.md": "unrelated"})
	x.actAs(t, "owner")
	x.want(t, "POST", "/api/projects/1/repositories/1/sync", `{}`, http.StatusOK)
	commitC := x.commitOf(t)
	rv := x.review(t, "protected", cand)
	if nc, _ := rv["newer_commits"].(obj); nc == nil || nc["commit"] != commitC || !strings.Contains(nc["message"].(string), "do not change what this request runs") {
		t.Errorf("newer_commits = %v, want commit %s and the sentence", rv["newer_commits"], commitC)
	}

	if _, err := x.db.DB().Exec(`UPDATE revision_snapshots SET state = 'missing' WHERE id = (SELECT snapshot_id FROM run_approvals WHERE id = ?)`, appID); err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "protected")
	e := x.refused(t, "POST", x.approvePath(cand), approveBody(tok, true), http.StatusConflict, "review_stale")
	fresh, _ := e["details"].(obj)["review_token"].(string)
	if !strings.HasPrefix(fresh, "r_") {
		t.Fatalf("details = %v, want a fresh token", e["details"])
	}
	again := x.review(t, "protected", cand)
	u := again["unknown"].([]any)
	if len(u) != 1 || !strings.Contains(u[0].(obj)["why"].(string), "no longer kept") || again["comparison"].(obj)["compared"] != false {
		t.Errorf("after the files went: unknown = %v, comparison = %v", u, again["comparison"])
	}
	x.actAs(t, "protected")
	x.refused(t, "POST", x.approvePath(cand), approveBody(fresh, false), http.StatusConflict, "review_unknown_not_accepted")
	x.want(t, "POST", x.approvePath(cand), approveBody(fresh, true), http.StatusOK)
}

// 4C: a schedule held because a server changed is asked for again with no
// revision in force; its review shows the servers beside the last approval,
// field by field. Here Git also moved to B, so the request is at B and the
// last approval's files (A) are gone: that part is unknown.
func TestImpactTargetsBesideTheLastApproval(t *testing.T) {
	x := newApprovalAPI(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.pushB(t)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"uses_sudo": true}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	s := x.schedule(t, schID)
	if s["hold_reason"] != "inputs_changed" {
		t.Fatalf("schedule = %v, want held with inputs_changed", s)
	}
	fresh := id(s["approval"].(obj)["approval_id"])
	rv := x.review(t, "protected", fresh)
	b, _ := rv["baseline"].(obj)
	if b == nil || id(b["approval_id"]) != appID || b["in_force"] != false {
		t.Fatalf("baseline = %v, want the last approval, not in force", rv["baseline"])
	}
	var become obj
	for _, f := range rv["targets"].([]any)[0].(obj)["fields"].([]any) {
		if f.(obj)["field"] == "become" {
			become = f.(obj)
		}
	}
	if become == nil || become["baseline"] != "no" || become["candidate"] != "yes" || become["actual"] != "yes" || become["changed"] != true {
		t.Errorf("become = %v, want no in the last approval, yes now", become)
	}
	u := rv["unknown"].([]any)
	if len(u) != 1 || !strings.Contains(u[0].(obj)["why"].(string), "last approval's files are no longer kept") {
		t.Errorf("unknown = %v, want the last approval's files", u)
	}
	if cmp := rv["comparison"].(obj); cmp["compared"] != false || !strings.Contains(cmp["why_not"].(string), "no longer kept") {
		t.Errorf("comparison = %v, want not compared, saying why", cmp)
	}
	noSecrets(t, rv)
	// Unknown, so approving needs it accepted.
	x.actAs(t, "protected")
	x.refused(t, "POST", x.approvePath(fresh), approveBody(rv["review_token"].(string), false), http.StatusConflict, "review_unknown_not_accepted")
}

// Same commit after the hold: the request shares the last approval's
// snapshot, so the files are compared (none changed) and only the target
// moved; nothing is unknown.
func TestImpactSameFilesOnlyTheTargetMoved(t *testing.T) {
	x := newApprovalAPI(t)
	schID, appID := x.nightly(t)
	x.approveAs(t, "protected", appID, http.StatusOK)
	x.actAs(t, "owner")
	x.want(t, "PATCH", fmt.Sprintf("/api/projects/1/servers/%d", x.server), `{"uses_sudo": true}`, http.StatusOK)
	x.due(t, schID)
	x.waitAll(t)
	fresh := id(x.schedule(t, schID)["approval"].(obj)["approval_id"])
	rv := x.review(t, "protected", fresh)
	cmp := rv["comparison"].(obj)
	if cmp["compared"] != true || !slices.Equal(strs(cmp["labels"]), []string{"no_file_changes", "targets_changed"}) || len(rv["unknown"].([]any)) != 0 {
		t.Errorf("comparison = %v, unknown = %v, want compared, no file changes, the target moved, nothing unknown", cmp, rv["unknown"])
	}
}
