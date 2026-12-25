package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"mangest/internal/credentials"
)

// docs/api-slice-7.md, "may_decide": worked out for the caller, on every
// approval the list returns.
func TestMayDecide(t *testing.T) {
	x := newApprovalAPI(t)
	pending := x.ask(t, "may decide")
	expired := x.ask(t, "too late")
	if _, err := x.db.DB().Exec(`UPDATE run_approvals SET expires_at = '2000-01-01T00:00:00Z' WHERE id = ?`, expired); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who  string
		want bool
	}{
		{"requester", false}, // the asker
		{"admin", true},
		{"owner", false},    // saved version 1, which it is for (D12)
		{"protected", true}, // operator with may_run_protected
		{"operator", false}, // operator without it
		{"viewer", false},
	} {
		t.Run(c.who, func(t *testing.T) {
			x.actAs(t, c.who)
			if got := x.approval(t, pending)["may_decide"]; got != c.want {
				t.Errorf("pending: may_decide %v, want %v", got, c.want)
			}
			if got := x.approval(t, expired)["may_decide"]; got != false {
				t.Errorf("expired: may_decide %v, want false", got)
			}
		})
	}
	// A decided request: no one may decide it.
	x.actAs(t, "admin")
	x.want(t, "POST", fmt.Sprintf("/api/projects/1/approvals/%d/reject", pending), `{}`, http.StatusOK)
	if got := x.approval(t, pending)["may_decide"]; got != false {
		t.Errorf("rejected: may_decide %v", got)
	}
}

// docs/api-slice-7.md, "Send a test": admin only; one attempt through the
// checked path, so a name resolving to loopback is refused; kept in the
// attempts with no run; no secret in the answer.
func TestWebhookTestCall(t *testing.T) {
	x := newApprovalAPI(t)
	const marker = "zz-x4-marker-93c1"
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	addr, err := x.creds.Create(context.Background(), 1, "hook-url", credentials.KindSecret, "http://hooks.example.test:"+u.Port()+"/"+marker)
	if err != nil {
		t.Fatal(err)
	}
	x.actAs(t, "owner")
	wh := x.want(t, "POST", "/api/projects/1/webhooks", fmt.Sprintf(`{"name": "ops", "url_credential_id": %d}`, addr.ID), http.StatusCreated)
	path := fmt.Sprintf("/api/projects/1/webhooks/%d/test", id(wh["id"]))

	for _, who := range []string{"viewer", "operator", "protected"} {
		x.actAs(t, who)
		x.refused(t, "POST", path, `{}`, http.StatusForbidden, "forbidden")
	}

	x.actAs(t, "admin")
	got := x.want(t, "POST", path, `{}`, http.StatusOK)
	if hits.Load() != 0 {
		t.Fatal("the test reached an address that resolves to loopback")
	}
	if got["status_code"] != nil || got["error"] == "" || got["run_id"] != nil || got["attempt"] != float64(1) {
		t.Errorf("answer %v", got)
	}
	list := x.want(t, "GET", "/api/projects/1/webhooks", "", http.StatusOK)
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), marker) || strings.Contains(fmt.Sprint(got), marker) {
		t.Error("the address is in an answer")
	}
	attempts := list["webhooks"].([]any)[0].(obj)["attempts"].([]any)
	if len(attempts) != 1 || attempts[0].(obj)["run_id"] != nil || attempts[0].(obj)["delivery_id"] != got["delivery_id"] {
		t.Errorf("attempts %v", attempts)
	}
	if n := x.count(t, `SELECT count(*) FROM audit_events WHERE action = 'project.webhook_tested'`); n != 1 {
		t.Errorf("%d test events, want 1", n)
	}
	x.refused(t, "POST", "/api/projects/1/webhooks/999/test", `{}`, http.StatusNotFound, "webhook_not_found")
}
