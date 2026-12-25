package people

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mangest/internal/access"
	"mangest/internal/store"
)

func newService(t *testing.T) (*Service, *access.Service, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st.DB(), Config{}), access.New(st.DB(), access.Config{}), st
}

// keeper is the check a write to a group makes for the person with id.
func keeper(t *testing.T, acc *access.Service, id int64) access.GroupCheck {
	t.Helper()
	p, err := acc.Person(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return access.GroupKeeper(p)
}

func TestEmailIsLowerCaseAndUnique(t *testing.T) {
	s, _, _ := newService(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, NewUser{Email: "Sari@Example.Test", DisplayName: "Sari"})
	if err != nil || u.Email != "sari@example.test" {
		t.Fatalf("user %+v, %v", u, err)
	}
	var taken *NameTakenError
	if _, err := s.CreateUser(ctx, NewUser{Email: "SARI@example.test", DisplayName: "Other"}); !errors.As(err, &taken) || taken.Field != "email" {
		t.Errorf("same email in capitals: %v", err)
	}
	var fe *FieldError
	for _, email := range []string{"", "x", "a@", "@b", "a@b@c", "a\n@b"} {
		if _, err := s.CreateUser(ctx, NewUser{Email: email, DisplayName: "x"}); !errors.As(err, &fe) || fe.Field != "email" {
			t.Errorf("email %q: %v", email, err)
		}
	}
}

func TestOnlyOwnerStays(t *testing.T) {
	s, _, _ := newService(t)
	ctx := context.Background()
	no, yes := false, true
	for _, ch := range []UserChange{{IsOwner: &no}, {Disabled: &yes}} {
		if _, err := s.UpdateUser(ctx, store.AdminUserID, ch); !errors.Is(err, ErrLastOwner) {
			t.Errorf("%+v: %v", ch, err)
		}
	}
	// Changing nothing about the owner mark is allowed.
	if _, err := s.UpdateUser(ctx, store.AdminUserID, UserChange{IsOwner: &yes, Disabled: &no}); err != nil {
		t.Error(err)
	}
	if _, err := s.UpdateUser(ctx, 99, UserChange{Disabled: &yes}); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("no such user: %v", err)
	}
}

func TestGroupsAndRoles(t *testing.T) {
	s, acc, st := newService(t)
	ctx := context.Background()
	owner := keeper(t, acc, store.AdminUserID)
	u, err := s.CreateUser(ctx, NewUser{Email: "u@example.test", DisplayName: "U"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'two', 'Two', 1, '2026-12-06T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	viewers, err := s.CreateGroup(ctx, NewGroup{Name: "Viewers"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	admins, err := s.CreateGroup(ctx, NewGroup{Name: "Admins", ProjectID: 1}, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []int64{viewers.ID, admins.ID} {
		if err := s.AddToGroup(ctx, g, u.ID, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetGroupRole(ctx, 1, viewers.ID, access.Viewer); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGroupRole(ctx, 1, admins.ID, access.Admin); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGroupRole(ctx, 2, admins.ID, access.Admin); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("own group in another project: %v", err)
	}
	if err := s.SetGroupRole(ctx, 2, viewers.ID, access.Operator); err != nil {
		t.Fatal(err)
	}
	role := func(project int64) access.Role {
		t.Helper()
		p, err := acc.Person(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		r, err := acc.Role(ctx, p, project)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := role(1); r != access.Admin {
		t.Errorf("role %v, want admin", r)
	}
	if err := s.RemoveFromGroup(ctx, admins.ID, u.ID, owner); err != nil {
		t.Fatal(err)
	}
	if r := role(1); r != access.Viewer {
		t.Errorf("role %v, want viewer", r)
	}
	if err := s.DeleteGroup(ctx, viewers.ID, owner); err != nil {
		t.Fatal(err)
	}
	if r1, r2 := role(1), role(2); r1 != access.None || r2 != access.None {
		t.Errorf("roles %v %v after the group went", r1, r2)
	}
	if roles, err := s.Roles(ctx, viewers.ID); err != nil || len(roles) != 0 {
		t.Errorf("roles %v, %v", roles, err)
	}
	if _, err := s.CreateGroup(ctx, NewGroup{Name: "ADMINS"}, owner); err == nil {
		t.Error("a second group with the slug admins")
	}
}

// groupState is every row a write to a group can change, the trail
// included, as text to compare.
func groupState(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	for _, query := range []string{
		`SELECT id, project_id, slug, name, description FROM user_groups ORDER BY id`,
		`SELECT group_id, user_id FROM user_group_members ORDER BY group_id, user_id`,
		`SELECT project_id, group_id, role FROM project_groups ORDER BY project_id, group_id`,
		`SELECT id, project_id, action, subject_type, subject_id, subject_name, changes_json FROM audit_events ORDER BY id`,
	} {
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if s, ok := v.([]byte); ok {
					vals[i] = string(s)
				}
			}
			fmt.Fprintln(&b, vals...)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
		b.WriteString("--\n")
	}
	return b.String()
}

// groupWrite is one of the five writes to a group, made with check.
type groupWrite struct {
	name string
	do   func(check access.GroupCheck) error
}

func groupWrites(s *Service, group, member, other int64) []groupWrite {
	ctx := context.Background()
	renamed := "Renamed"
	return []groupWrite{
		{"create", func(c access.GroupCheck) error {
			_, err := s.CreateGroup(ctx, NewGroup{Name: "Late shift", ProjectID: 1}, c)
			return err
		}},
		{"rename", func(c access.GroupCheck) error {
			_, err := s.UpdateGroup(ctx, group, GroupChange{Name: &renamed}, c)
			return err
		}},
		{"add", func(c access.GroupCheck) error { return s.AddToGroup(ctx, group, other, c) }},
		{"remove", func(c access.GroupCheck) error { return s.RemoveFromGroup(ctx, group, member, c) }},
		{"delete", func(c access.GroupCheck) error { return s.DeleteGroup(ctx, group, c) }},
	}
}

// A write to a project's own group asks internal/access
// inside its own transaction. An admin who passed the check while the
// owner allowed it, and lost the right before the write, changes nothing
// and leaves nothing in the trail.
func TestRevokedRightChangesNothing(t *testing.T) {
	yes := true
	for _, c := range []struct {
		name   string
		revoke func(s *Service, db *sql.DB, admin int64) error
		needs  string // "" for project_not_found
	}{
		{"delegation off", func(_ *Service, db *sql.DB, _ int64) error {
			_, err := db.Exec(`UPDATE projects SET admins_manage_groups = 0 WHERE id = 1`)
			return err
		}, access.NeedsOwner},
		{"made a viewer", func(s *Service, _ *sql.DB, admin int64) error {
			return s.SetPersonRole(context.Background(), 1, admin, access.Viewer)
		}, "admin"},
		{"role taken away", func(s *Service, _ *sql.DB, admin int64) error {
			return s.RemovePersonRole(context.Background(), 1, admin)
		}, ""},
		{"disabled", func(s *Service, _ *sql.DB, admin int64) error {
			_, err := s.UpdateUser(context.Background(), admin, UserChange{Disabled: &yes})
			return err
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, acc, st := newService(t)
			ctx := context.Background()
			db := st.DB()
			owner := keeper(t, acc, store.AdminUserID)
			var ids [3]int64
			for i, name := range []string{"pat", "sari", "budi"} {
				u, err := s.CreateUser(ctx, NewUser{Email: name + "@example.test", DisplayName: name})
				if err != nil {
					t.Fatal(err)
				}
				ids[i] = u.ID
			}
			admin, member, other := ids[0], ids[1], ids[2]
			if err := s.SetPersonRole(ctx, 1, admin, access.Admin); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE projects SET admins_manage_groups = 1 WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			g, err := s.CreateGroup(ctx, NewGroup{Name: "Day shift", ProjectID: 1}, owner)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.AddToGroup(ctx, g.ID, member, owner); err != nil {
				t.Fatal(err)
			}
			if err := s.SetGroupRole(ctx, 1, g.ID, access.Operator); err != nil {
				t.Fatal(err)
			}

			// The admin is let through while the owner allows it.
			pat, err := acc.Person(ctx, admin)
			if err != nil {
				t.Fatal(err)
			}
			if err := acc.RequireGroupKeeper(ctx, pat, 1); err != nil {
				t.Fatalf("before: %v", err)
			}
			if err := c.revoke(s, db, admin); err != nil {
				t.Fatal(err)
			}
			before := groupState(t, db)
			for _, w := range groupWrites(s, g.ID, member, other) {
				err := w.do(access.GroupKeeper(pat))
				var fe *access.ForbiddenError
				switch {
				case c.needs == "" && !errors.Is(err, access.ErrProjectNotFound):
					t.Errorf("%s: %v, want the project not found", w.name, err)
				case c.needs != "" && (!errors.As(err, &fe) || fe.Needs != c.needs):
					t.Errorf("%s: %v, want forbidden, needs %s", w.name, err, c.needs)
				}
			}
			if after := groupState(t, db); after != before {
				t.Errorf("the refused writes changed the records:\nbefore\n%safter\n%s", before, after)
			}
		})
	}
}

// The check runs while the write holds the database's write
// lock, so an owner's change cannot land between the check and the write.
func TestGroupCheckHoldsTheWriteLock(t *testing.T) {
	s, acc, st := newService(t)
	ctx := context.Background()
	db := st.DB()
	owner := keeper(t, acc, store.AdminUserID)
	var ids [2]int64
	for i, name := range []string{"sari", "budi"} {
		u, err := s.CreateUser(ctx, NewUser{Email: name + "@example.test", DisplayName: name})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = u.ID
	}
	g, err := s.CreateGroup(ctx, NewGroup{Name: "Day shift", ProjectID: 1}, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddToGroup(ctx, g.ID, ids[0], owner); err != nil {
		t.Fatal(err)
	}
	for _, w := range groupWrites(s, g.ID, ids[0], ids[1]) {
		landed := make(chan error, 1)
		check := func(ctx context.Context, tx access.Querier, project int64) error {
			if _, ok := tx.(*sql.Tx); !ok {
				t.Errorf("%s: the check reads through %T, not the write's transaction", w.name, tx)
			}
			// The owner turns delegation over while the check runs.
			go func() {
				_, err := db.Exec(`UPDATE projects SET admins_manage_groups = 1 - admins_manage_groups WHERE id = 1`)
				landed <- err
			}()
			select {
			case err := <-landed:
				landed <- err
				t.Errorf("%s: another change landed while the check ran (%v)", w.name, err)
			case <-time.After(100 * time.Millisecond):
			}
			return owner(ctx, tx, project)
		}
		if err := w.do(check); err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
		// The other change lands once the write is done.
		if err := <-landed; err != nil {
			t.Errorf("%s: the owner's change: %v", w.name, err)
		}
	}
}

func TestGroupWriteNeedsACheck(t *testing.T) {
	s, acc, st := newService(t)
	ctx := context.Background()
	g, err := s.CreateGroup(ctx, NewGroup{Name: "Crew"}, keeper(t, acc, store.AdminUserID))
	if err != nil {
		t.Fatal(err)
	}
	before := groupState(t, st.DB())
	for _, w := range groupWrites(s, g.ID, store.AdminUserID, store.AdminUserID) {
		if err := w.do(nil); !errors.Is(err, errNoCheck) {
			t.Errorf("%s with no check: %v", w.name, err)
		}
	}
	if after := groupState(t, st.DB()); after != before {
		t.Errorf("writes with no check changed the records:\nbefore\n%safter\n%s", before, after)
	}
}

func TestDisablingUserRevokesSessions(t *testing.T) {
	s, _, st := newService(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, NewUser{Email: "sari@example.test", DisplayName: "Sari"})
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	if _, err := db.Exec(`INSERT INTO sessions (user_id, token_hash, created_at, last_seen_at, expires_at) VALUES (?, 'hash-1', '2026-12-08T00:00:00Z', '2026-12-08T00:00:00Z', '2099-01-01T00:00:00Z')`, u.ID); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := s.UpdateUser(ctx, u.ID, UserChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, u.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("sessions remaining for disabled user = %d, want 0", count)
	}
}
