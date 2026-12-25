package servers

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"mangest/internal/ansible/ansibletest"
)

func checks(statuses ...string) []Check {
	names := []string{CheckLogin, CheckPython, CheckSudo}
	var out []Check
	for i, s := range statuses {
		out = append(out, Check{Name: names[i], Status: s, Message: names[i] + " " + s})
	}
	return out
}

// A server's status follows the contract's table. A failed login with text
// SSH did not print is failed: the sorting of what SSH printed is
// TestLoginStatusFromRecordedText's.
func TestStatusOf(t *testing.T) {
	const p, f, s = StatusPassed, StatusFailed, "skipped"
	for _, c := range []struct {
		name      string
		test      Test
		want, why string
	}{
		{"never tested", Test{}, "not_tested", ""},
		{"all passed", Test{Status: p, Checks: checks(p, p, p)}, "ready", ""},
		{"login failed, no text", Test{Status: f, Checks: checks(f, s, s)}, "failed", "login failed"},
		{"sudo failed", Test{Status: f, Checks: checks(p, p, f)}, "sudo_failed", "sudo failed"},
		{"python failed", Test{Status: f, Checks: checks(p, f)}, "failed", "python failed"},
		{"python and sudo failed", Test{Status: f, Checks: checks(p, f, f)}, "failed", "python failed"},
		{"failed without a failed check", Test{Status: f, Checks: checks(p, p)}, "failed", ""},
	} {
		if got := statusOf(c.test); got != c.want {
			t.Errorf("%s: status %q, want %q", c.name, got, c.want)
		}
		if got := reasonOf(c.test); got != c.why {
			t.Errorf("%s: reason %q, want %q", c.name, got, c.why)
		}
	}
}

type recorded struct {
	project, environment int64
	status               string
	testedAt             sql.NullString
	groups               []string
}

func readColumns(t *testing.T, db *sql.DB, id int64) recorded {
	t.Helper()
	var c recorded
	err := db.QueryRow(`SELECT project_id, environment_id, status, tested_at FROM servers WHERE id = ?`, id).
		Scan(&c.project, &c.environment, &c.status, &c.testedAt)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name FROM server_groups WHERE server_id = ? ORDER BY name`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			t.Fatal(err)
		}
		c.groups = append(c.groups, g)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return c
}

// A server is recorded in project 1 and environment 1, its groups one row
// each in server_groups, answered sorted, and its status and tested_at
// columns follow every test. Its groups go with it.
func TestServerColumnsFollowTheTest(t *testing.T) {
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-root"))
	svc, clk, _ := newService(t)
	ctx := context.Background()

	in := input(ansibletest.RecordedHost, ConnectionSSH)
	in.Groups = Some([]string{"web", "db"})
	in.UsesSudo = yes()
	web, err := createTested(t, svc, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(web.Groups, []string{"db", "web"}) {
		t.Errorf("create answered groups %q, want [db web]", web.Groups)
	}
	got := readColumns(t, svc.db, web.ID)
	if got.project != 1 || got.environment != 1 || got.status != "ready" ||
		got.testedAt.String != web.Test.TestedAt.UTC().Format(time.RFC3339) || !slices.Equal(got.groups, []string{"db", "web"}) {
		t.Errorf("after create: %+v", got)
	}
	if again, err := svc.Get(ctx, 1, web.ID); err != nil || !slices.Equal(again.Groups, web.Groups) {
		t.Errorf("get answered groups %q, %v", again.Groups, err)
	}

	clk.Add(time.Minute)
	ansibletest.FakeAnsible(t, ansibletest.Recorded(t, "ping-ok"), ansibletest.Recorded(t, "id-sudo-password"))
	retested, err := svc.Retest(ctx, 1, web.ID)
	if err != nil {
		t.Fatal(err)
	}
	got = readColumns(t, svc.db, web.ID)
	if got.status != "sudo_failed" || got.testedAt.String != retested.Test.TestedAt.UTC().Format(time.RFC3339) ||
		!slices.Equal(got.groups, []string{"db", "web"}) {
		t.Errorf("after retest: %+v", got)
	}

	if err := svc.Delete(ctx, 1, web.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := svc.db.QueryRow(`SELECT count(*) FROM server_groups`).Scan(&left); err != nil || left != 0 {
		t.Errorf("server_groups rows left after delete: %d, %v", left, err)
	}
}
