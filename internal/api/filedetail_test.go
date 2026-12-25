package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A server from a followed file is tested with the file itself, so
// Ansible's text can quote any variable the repository sets for the host.
// Only ansible_host, ansible_port, ansible_user and ansible_connection may
// be stored, logged or returned, so none of that text is: here a variable
// holding a marker makes real Ansible fail on this machine, and the marker
// is in no answer, no row of the database and no log line. The
// repository's ansible.cfg asks Ansible for a log and a file per result,
// and Ansible writes neither.
func TestFileTestKeepsNoOtherVariable(t *testing.T) {
	const marker = "mangest-marker-5d1c9e"
	ansibleOut := t.TempDir()
	a := newInventoryAPI(t, map[string]string{
		"inventories/odd.ini": "[web]\nweb-1 ansible_connection=local " +
			"ansible_python_interpreter=/nonexistent/" + marker + "/python3 note=" + marker + "\n",
		"ansible.cfg": "[defaults]\nlog_path = " + filepath.Join(ansibleOut, "ansible.log") + "\n" +
			"callbacks_enabled = ansible.builtin.tree\n\n[callback_tree]\ndirectory = " + filepath.Join(ansibleOut, "tree") + "\n",
	})
	src := decodeSource(t, call(t, a.ts, "POST", "/api/projects/1/inventory-sources",
		`{"repository_id": 1, "path": "inventories/odd.ini", "environment_id": 1}`), http.StatusCreated)
	if src.ServerCount != 1 {
		t.Fatalf("followed file %+v", src)
	}

	var srv serverJSON
	deadline := time.Now().Add(60 * time.Second)
	for {
		var list struct {
			Servers []serverJSON `json:"servers"`
		}
		decodeStrict(t, call(t, a.ts, "GET", "/api/projects/1/servers", ""), http.StatusOK, &list)
		if len(list.Servers) == 1 && list.Servers[0].Status != "not_tested" {
			srv = list.Servers[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("servers %+v still not tested", list.Servers)
		}
		time.Sleep(100 * time.Millisecond)
	}
	answers := map[string][]byte{}
	retest := call(t, a.ts, "POST", fmt.Sprintf("/api/projects/1/servers/%d/test", srv.ID), "")
	answers["the test call"] = retest.body
	answers["the server"] = call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/servers/%d", srv.ID), "").body
	answers["the server list"] = call(t, a.ts, "GET", "/api/projects/1/servers", "").body
	answers["the followed file"] = call(t, a.ts, "GET", fmt.Sprintf("/api/projects/1/inventory-sources/%d", src.ID), "").body
	answers["the events"] = call(t, a.ts, "GET", "/api/projects/1/events", "").body

	// The test did run Ansible with the variable, and says what went wrong.
	var after serverJSON
	decodeStrict(t, retest, http.StatusOK, &after)
	if after.Status != "failed" || len(after.Test.Checks) != 2 || after.Test.Checks[1].Name != "python" ||
		!strings.Contains(after.Test.Checks[1].Detail, "The module interpreter was not found.") {
		t.Errorf("test %+v, want the python check failed for the interpreter", after.Test)
	}
	for what, body := range answers {
		if strings.Contains(string(body), marker) {
			t.Errorf("%s holds the marker: %s", what, body)
		}
	}
	if err := a.servers.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a.logs.String(), marker) {
		t.Errorf("the log holds the marker:\n%s", a.logs.String())
	}
	for _, where := range rowsHolding(t, a.db, marker) {
		t.Errorf("the database holds the marker in %s", where)
	}
	err := filepath.WalkDir(ansibleOut, func(p string, _ os.DirEntry, err error) error {
		if err == nil && p != ansibleOut {
			t.Errorf("Ansible wrote %s, where the repository's ansible.cfg asked", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// rowsHolding lists, as table.column, every value of the database that
// holds s.
func rowsHolding(t *testing.T, db *sql.DB, s string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	var out []string
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		vals := make([]sql.RawBytes, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if strings.Contains(string(v), s) {
					out = append(out, table+"."+cols[i])
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}
