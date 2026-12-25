package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/standards"
)

type apiMemberAdapter struct {
	access *access.Service
}

func (a apiMemberAdapter) Members(ctx context.Context, project int64) ([]standards.Member, error) {
	list, err := a.access.Members(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]standards.Member, len(list))
	for i, m := range list {
		out[i] = standards.Member{ID: m.User.ID, Name: m.User.DisplayName}
	}
	return out, nil
}

// Mirror structs for ui-controls-types.ts, decoded with DisallowUnknownFields.
type uiPersonRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type uiControlCounts struct {
	NotMet        int `json:"not_met"`
	Accepted      int `json:"accepted"`
	CheckFailed   int `json:"check_failed"`
	Unknown       int `json:"unknown"`
	NotReported   int `json:"not_reported"`
	NotApplicable int `json:"not_applicable"`
	Met           int `json:"met"`
}

type uiCellEvidence struct {
	Status  string          `json:"status"`
	Current bool            `json:"current"`
	Counts  uiControlCounts `json:"counts"`
}

type uiControlsReport struct {
	Status      string  `json:"status"`
	Message     string  `json:"message"`
	RunID       *int64  `json:"run_id"`
	TaskVersion *int    `json:"task_version"`
	CommitHash  string  `json:"commit_hash"`
	ObservedAt  *string `json:"observed_at"`
	Current     bool    `json:"current"`
	Earlier     bool    `json:"earlier"`
}

type uiControlException struct {
	ID        int64        `json:"id"`
	ControlID string       `json:"control_id"`
	ServerID  int64        `json:"server_id"`
	Reason    string       `json:"reason"`
	Owner     uiPersonRef  `json:"owner"`
	ExpiresAt string       `json:"expires_at"`
	CreatedAt string       `json:"created_at"`
	CreatedBy uiPersonRef  `json:"created_by"`
	State     string       `json:"state"`
	RevokedAt *string      `json:"revoked_at"`
	RevokedBy *uiPersonRef `json:"revoked_by"`
}

type uiControlReference struct {
	Source      string `json:"source"`
	Edition     string `json:"edition"`
	Profile     string `json:"profile"`
	Reference   string `json:"reference"`
	Status      string `json:"status"`
	Limitations string `json:"limitations"`
}

type uiControl struct {
	ID         string               `json:"id"`
	Title      string               `json:"title"`
	Outcome    *string              `json:"outcome"`
	Shown      string               `json:"shown"`
	Observed   string               `json:"observed"`
	Expected   string               `json:"expected"`
	Exception  *uiControlException  `json:"exception"`
	References []uiControlReference `json:"references"`
}

type uiControlsReply struct {
	Report   uiControlsReport `json:"report"`
	Controls []uiControl      `json:"controls"`
}

type uiExceptionsReply struct {
	Exceptions []uiControlException `json:"exceptions"`
}

type uiStoredReference struct {
	Source      string       `json:"source"`
	Edition     string       `json:"edition"`
	Profile     string       `json:"profile"`
	Reference   string       `json:"reference"`
	Platform    string       `json:"platform"`
	Limitations string       `json:"limitations"`
	Status      string       `json:"status"`
	ReviewNote  string       `json:"review_note"`
	ReviewedBy  *uiPersonRef `json:"reviewed_by"`
	ReviewedAt  *string      `json:"reviewed_at"`
}

type uiReferencesReply struct {
	References []uiStoredReference `json:"references"`
}

func decodeControlsStrict(t *testing.T, raw []byte, dst any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		t.Fatalf("strict decode failed: %v\nbody: %s", err, raw)
	}
}

func (a *taskAPI) rawCall(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, a.ts.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

var evidencePack = map[string]string{
	"playbooks/marker.yml": standardPack["playbooks/marker.yml"],
	"playbooks/check.yml": `- name: Check sign-in
  hosts: all
  gather_facts: false
  tasks:
    - name: Report
      ansible.builtin.debug:
        msg: "ok"
`,
	".mangest/tasks/sign-in.yml": `playbook: playbooks/check.yml
name: Sign-in check
changes_servers: false
evidence:
  format: mangest.control-evidence/1
  check: cis-sign-in
  revision: 1
  controls:
    - id: ssh-maxauthtries
      title: SSH allows 4 tries or fewer
    - id: root-path
      title: Root path is clean
`,
}

func TestControlsExceptionsAndReferencesAPI(t *testing.T) {
	a := newTaskAPI(t, evidencePack)
	noCatTask := a.markerTask(t, filepath.Join(t.TempDir(), "marker"))
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/pins", noCatTask), `{"pins": [{"environment_id": 1, "group_name": "web"}]}`, http.StatusOK)
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/standard", noCatTask), `{"standard": true}`, http.StatusOK)

	// GET /standards with no catalog anywhere has "evidence": null.
	_, gridBytes := a.rawCall(t, "GET", "/api/projects/1/standards", "")
	if !strings.Contains(string(gridBytes), `"evidence":null`) {
		t.Fatalf("expected evidence:null on cell without catalog: %s", gridBytes)
	}

	// Enable task_files on the repository so .mangest/tasks/sign-in.yml is loaded.
	a.want(t, "PATCH", "/api/projects/1/repositories/1", `{"task_files": true}`, http.StatusOK)
	tasksList := a.want(t, "GET", "/api/projects/1/tasks", "", http.StatusOK)["tasks"].([]any)
	var catTask int64
	for _, item := range tasksList {
		m := item.(obj)
		if m["slug"] == "sign-in" {
			catTask = id(m["id"])
		}
	}
	if catTask == 0 {
		t.Fatal("sign-in task not found after sync")
	}
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/pins", catTask), `{"pins": [{"environment_id": 1, "group_name": "web"}]}`, http.StatusOK)
	a.want(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/standard", catTask), `{"standard": true}`, http.StatusOK)

	viewer := a.person(t, "viewer", "viewer")
	outsider := addUser(t, a.db.DB(), "outsider")

	// Role check before body: viewer with broken JSON gets 403, outsider gets 404.
	a.as.id.Store(viewer)
	e := a.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions", catTask), `{`, http.StatusForbidden, "forbidden")
	if d, _ := e["details"].(obj); d == nil || d["needs"] != "admin" {
		t.Errorf("details = %v, want needs admin", e["details"])
	}
	a.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions/1/revoke", catTask), `{bad`, http.StatusForbidden, "forbidden")
	a.refused(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/control-references/ssh-maxauthtries", catTask), `{`, http.StatusForbidden, "forbidden")

	a.as.id.Store(outsider)
	a.refused(t, "GET", fmt.Sprintf("/api/projects/1/standards/%d/servers/1/controls", catTask), "", http.StatusNotFound, "project_not_found")
	a.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions", catTask), `{}`, http.StatusNotFound, "project_not_found")
	a.refused(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions", catTask), "", http.StatusNotFound, "project_not_found")

	// Viewer can read controls and list exceptions (empty [] never null).
	a.as.id.Store(viewer)
	status, rawControls := a.rawCall(t, "GET", fmt.Sprintf("/api/projects/1/standards/%d/servers/1/controls", catTask), "")
	if status != http.StatusOK {
		t.Fatalf("GET controls status %d: %s", status, rawControls)
	}
	var ctrlReply uiControlsReply
	decodeControlsStrict(t, rawControls, &ctrlReply)
	if ctrlReply.Report.Status != "none" || len(ctrlReply.Controls) != 2 || !strings.Contains(string(rawControls), `"references":[]`) {
		t.Fatalf("unexpected controls reply: %s", rawControls)
	}

	status, rawExcs := a.rawCall(t, "GET", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions", catTask), "")
	if status != http.StatusOK || !strings.Contains(string(rawExcs), `"exceptions":[]`) {
		t.Fatalf("GET exceptions status %d: %s", status, rawExcs)
	}
	var excsReply uiExceptionsReply
	decodeControlsStrict(t, rawExcs, &excsReply)

	// Not-found and no-catalog checks.
	a.refused(t, "GET", "/api/projects/1/standards/999/servers/1/controls", "", http.StatusNotFound, "task_not_found")
	a.refused(t, "GET", fmt.Sprintf("/api/projects/1/standards/%d/servers/999/controls", catTask), "", http.StatusNotFound, "server_not_found")
	a.refused(t, "GET", fmt.Sprintf("/api/projects/1/standards/%d/servers/1/controls", noCatTask), "", http.StatusConflict, "task_has_no_catalog")

	// Admin writes: references, then exception create + revoke.
	a.as.id.Store(1)
	refPath := fmt.Sprintf("/api/projects/1/tasks/%d/control-references/ssh-maxauthtries", catTask)
	a.refused(t, "PUT", refPath, `{`, http.StatusBadRequest, "invalid_json")
	a.refused(t, "PUT", refPath, `{}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", fmt.Sprintf("/api/projects/1/tasks/%d/control-references/missing", catTask), `{"references": []}`, http.StatusUnprocessableEntity, "control_not_in_catalog")
	a.refused(t, "PUT", refPath, `{"references": [{"source":"CIS","edition":"v1","profile":"L1","reference":"5.1","status":"reviewed"}]}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "PUT", refPath, `{"references": [{"source":"CIS","edition":"v1","profile":"L1","reference":"5.1"},{"source":"CIS","edition":"v1","profile":"L1","reference":"5.2"}]}`, http.StatusUnprocessableEntity, "validation_error")

	status, rawRefs := a.rawCall(t, "PUT", refPath, `{"references": [{"source":"CIS Ubuntu","edition":"v1.0.0","profile":"Level 1","reference":"5.1.16","status":"reviewed","review_note":"Checked PDF"}]}`)
	if status != http.StatusOK {
		t.Fatalf("PUT references %d: %s", status, rawRefs)
	}
	var refsReply uiReferencesReply
	decodeControlsStrict(t, rawRefs, &refsReply)
	if len(refsReply.References) != 1 || refsReply.References[0].ReviewedBy == nil || refsReply.References[0].ReviewedAt == nil {
		t.Fatalf("unexpected references reply: %s", rawRefs)
	}

	// Clear references returns [].
	status, rawRefsEmpty := a.rawCall(t, "PUT", refPath, `{"references": []}`)
	if status != http.StatusOK || !strings.Contains(string(rawRefsEmpty), `"references":[]`) {
		t.Fatalf("clear references %d: %s", status, rawRefsEmpty)
	}

	// Create exception error cases + success + revoke.
	excPath := fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions", catTask)
	a.refused(t, "POST", excPath, `{`, http.StatusBadRequest, "invalid_json")
	a.refused(t, "POST", excPath, `{"extra":1}`, http.StatusUnprocessableEntity, "validation_error")
	a.refused(t, "POST", excPath, `{}`, http.StatusUnprocessableEntity, "validation_error")

	exp := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	otherSrv := a.want(t, "POST", "/api/projects/1/servers", `{"name": "db-1", "connection": "local", "groups": ["db"]}`, http.StatusCreated)
	otherSrvID := id(otherSrv["id"])

	a.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions", noCatTask),
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"ok","owner_user_id":1,"expires_at":%q}`, exp),
		http.StatusConflict, "task_has_no_catalog")
	a.refused(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"unknown-id","server_id":1,"reason":"ok","owner_user_id":1,"expires_at":%q}`, exp),
		http.StatusUnprocessableEntity, "control_not_in_catalog")
	a.refused(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":999,"reason":"ok","owner_user_id":1,"expires_at":%q}`, exp),
		http.StatusNotFound, "server_not_found")
	a.refused(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":%d,"reason":"ok","owner_user_id":1,"expires_at":%q}`, otherSrvID, exp),
		http.StatusUnprocessableEntity, "server_not_selected")
	a.refused(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"ok","owner_user_id":%d,"expires_at":%q}`, outsider, exp),
		http.StatusUnprocessableEntity, "exception_owner_not_member")
	a.refused(t, "POST", excPath,
		`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"ok","owner_user_id":1,"expires_at":"2020-01-01T00:00:00Z"}`,
		http.StatusUnprocessableEntity, "exception_expiry_invalid")

	status, rawCreated := a.rawCall(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"accepted for test","owner_user_id":%d,"expires_at":%q}`, viewer, exp))
	if status != http.StatusCreated {
		t.Fatalf("POST exception %d: %s", status, rawCreated)
	}
	var createdExc uiControlException
	decodeControlsStrict(t, rawCreated, &createdExc)
	if createdExc.State != "active" || createdExc.RevokedAt != nil || createdExc.RevokedBy != nil {
		t.Fatalf("created exception = %+v", createdExc)
	}
	var createdAction, createdType, createdSubjectName, createdChanges string
	var createdSubjectID int64
	if err := a.db.DB().QueryRow(`SELECT action, subject_type, subject_id, subject_name, changes_json FROM audit_events WHERE action = 'control_exception.created' ORDER BY id DESC LIMIT 1`).Scan(&createdAction, &createdType, &createdSubjectID, &createdSubjectName, &createdChanges); err != nil {
		t.Fatal(err)
	}
	if createdAction != "control_exception.created" || createdType != "task" || createdSubjectID != catTask || createdSubjectName != "ssh-maxauthtries" || !strings.Contains(createdChanges, `"exception_id"`) || !strings.Contains(createdChanges, `"owner_user_id"`) || strings.Contains(createdChanges, "accepted for test") {
		t.Fatalf("created trail = %s %s %d %s %s", createdAction, createdType, createdSubjectID, createdSubjectName, createdChanges)
	}

	// Second active is 409.
	a.refused(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"dup","owner_user_id":1,"expires_at":%q}`, exp),
		http.StatusConflict, "exception_already_active")

	// Revoke validation & idempotency.
	revPath := fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions/%d/revoke", catTask, createdExc.ID)
	a.refused(t, "POST", fmt.Sprintf("/api/projects/1/tasks/%d/control-exceptions/999/revoke", catTask), `{}`, http.StatusNotFound, "control_exception_not_found")
	a.refused(t, "POST", revPath, `{"extra":1}`, http.StatusUnprocessableEntity, "validation_error")

	status, rawRev1 := a.rawCall(t, "POST", revPath, `{}`)
	if status != http.StatusOK {
		t.Fatalf("revoke 1 %d: %s", status, rawRev1)
	}
	var revExc uiControlException
	decodeControlsStrict(t, rawRev1, &revExc)
	if revExc.State != "revoked" || revExc.RevokedAt == nil || revExc.RevokedBy == nil {
		t.Fatalf("revoked = %+v", revExc)
	}
	status, rawRev2 := a.rawCall(t, "POST", revPath, "")
	if status != http.StatusOK {
		t.Fatalf("revoke 2 %d: %s", status, rawRev2)
	}
	decodeControlsStrict(t, rawRev2, &revExc)
	var revokedEvents int
	if err := a.db.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'control_exception.revoked'`).Scan(&revokedEvents); err != nil || revokedEvents != 1 {
		t.Fatalf("revoked trail rows = %d (err=%v), want 1", revokedEvents, err)
	}
	var referenceEvents int
	if err := a.db.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'control_reference.updated'`).Scan(&referenceEvents); err != nil || referenceEvents != 2 {
		t.Fatalf("reference trail rows = %d (err=%v), want 2", referenceEvents, err)
	}

	// An expired open exception is revoked before its replacement is created.
	status, rawOld := a.rawCall(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"old exception","owner_user_id":%d,"expires_at":%q}`, viewer, exp))
	if status != http.StatusCreated {
		t.Fatalf("POST old exception %d: %s", status, rawOld)
	}
	var oldExc uiControlException
	decodeControlsStrict(t, rawOld, &oldExc)
	if _, err := a.db.DB().Exec(`UPDATE control_exceptions SET created_at = ?, expires_at = ? WHERE id = ?`, time.Now().UTC().Add(-2*time.Hour).Format(time.RFC3339), time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), oldExc.ID); err != nil {
		t.Fatal(err)
	}
	status, rawNew := a.rawCall(t, "POST", excPath,
		fmt.Sprintf(`{"control_id":"ssh-maxauthtries","server_id":1,"reason":"new exception","owner_user_id":%d,"expires_at":%q}`, viewer, exp))
	if status != http.StatusCreated {
		t.Fatalf("POST replacement %d: %s", status, rawNew)
	}
	var newExc uiControlException
	decodeControlsStrict(t, rawNew, &newExc)
	if newExc.ID == oldExc.ID {
		t.Fatalf("replacement reused exception id %d", oldExc.ID)
	}
	var replacementRevoked, replacementCreated int
	if err := a.db.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'control_exception.revoked' AND changes_json LIKE ?`, fmt.Sprintf(`%%"exception_id":[null,%d]%%`, oldExc.ID)).Scan(&replacementRevoked); err != nil {
		t.Fatal(err)
	}
	if err := a.db.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'control_exception.created' AND changes_json LIKE ?`, fmt.Sprintf(`%%"exception_id":[null,%d]%%`, newExc.ID)).Scan(&replacementCreated); err != nil {
		t.Fatal(err)
	}
	if replacementRevoked != 1 || replacementCreated != 1 {
		t.Fatalf("replacement trail rows revoked=%d created=%d", replacementRevoked, replacementCreated)
	}
	var oldRevokedAt sql.NullString
	if err := a.db.DB().QueryRow(`SELECT revoked_at FROM control_exceptions WHERE id = ?`, oldExc.ID).Scan(&oldRevokedAt); err != nil {
		t.Fatal(err)
	}
	if !oldRevokedAt.Valid {
		t.Fatalf("old exception %d was not revoked", oldExc.ID)
	}
}
