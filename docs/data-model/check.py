# Run: python3 docs/data-model/check.py
# Checks the proposed slice-2 schema: builds a slice-1 database from the real migration files, puts
# sample rows in, applies the proposal section by section with foreign keys on, each in its own
# transaction, then asserts what the schema promises.
import pathlib, re, sqlite3, tempfile, json
q0 = lambda db, sql: db.execute(sql).fetchall()
ROOT = pathlib.Path(__file__).resolve().parents[2]
PROPOSAL = (ROOT / "docs/data-model/data-model.sql").read_text()
T = "2026-12-06T02:15:04Z"
test = lambda status, checks: json.dumps({"status": status, "tested_at": T, "checks": [{"name": n, "status": s, "message": "", "detail": ""} for n, s in checks]})

with tempfile.TemporaryDirectory() as d:
    db = sqlite3.connect(pathlib.Path(d) / "t.db", isolation_level=None)
    db.execute("PRAGMA foreign_keys = ON")
    # A slice-1 database: the migrations before the first section of the proposal.
    for f in sorted((ROOT / "internal/store/migrations").glob("*.sql")):
        if int(f.name.split("_")[0]) >= 5: continue
        db.executescript(f.read_text())
    ins = "INSERT INTO servers (name, connection, address, ssh_user, ssh_port, ssh_key_path, groups_json, uses_sudo, created_at, test_json) VALUES (?,?,?,?,?,?,?,?,?,?)"
    db.execute(ins, ("web-1", "ssh", "192.0.2.10", "deploy", 22, "/k", '["web","prod"]', 1, T, test("passed", [("login", "passed"), ("python", "passed"), ("sudo", "passed")])))
    db.execute(ins, ("db-1", "ssh", "192.0.2.20", "deploy", 22, "/k", '["db"]', 1, T, test("failed", [("login", "failed"), ("python", "skipped"), ("sudo", "skipped")])))
    db.execute(ins, ("edge-2", "ssh", "192.0.2.61", "deploy", 22, "/k", '[]', 1, T, test("failed", [("login", "passed"), ("python", "passed"), ("sudo", "failed")])))
    db.execute(ins, ("old-1", "ssh", "192.0.2.70", "deploy", 22, "/k", '[]', 0, T, test("failed", [("login", "passed"), ("python", "failed")])))
    db.execute(ins, ("gone", "local", "", "", 0, "", '[]', 0, T, test("passed", [("login", "passed"), ("python", "passed")])))
    db.execute("DELETE FROM servers WHERE name = 'gone'")  # id 5 was given out and must never come back
    db.execute("INSERT INTO repositories (name, url, branch, commit_hash, synced_at, created_at) VALUES ('samples', '/tmp/x', 'main', 'abc', ?, ?)", (T, T))
    db.execute("""INSERT INTO runs (repository_id, playbook, arguments_json, dry_run, tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash, used_last_commit, ansible_version, started_by, started_at)
                  VALUES (1, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'succeeded', NULL, 'ok', '[]', 'abc', 0, '2.21', 'admin', ?)""", (T,))
    db.execute("INSERT INTO run_servers (run_id, position, server_id, server_name, status, ok) VALUES (1, 0, 1, 'web-1', 'ok', 2)")

    # Each numbered section is applied the way mangest applies a migration file: alone, inside one transaction.
    sections = re.split(r"(?m)^-{70,}\n(?=-- \d{4} )", PROPOSAL)[1:]
    out_sections = [re.match(r"-- (\d{4}) ", sec).group(1) for sec in sections]
    assert out_sections == ["0005", "0006", "0007", "0008", "0009", "0010", "0011", "0012", "0013", "0014", "0015", "0016", "0017", "0018", "0019", "0020", "0021", "0022", "0023", "0024", "0025", "0026", "0027", "0028", "0029", "0030", "0031", "0032", "0033", "0034", "0035", "0036", "0037", "0038", "0039", "0040", "0041", "0042"], out_sections
    for sec in sections:
        if sec.startswith("-- 0036 "):
            # Before 0036: a server edited by a person, a credential renamed (no target change), its value replaced,
            # and a host key seen to differ (no target change); one request made and decided in the second of the edit.
            audit_before_0036 = q0(db, "SELECT COALESCE(max(id), 0) FROM audit_events")[0][0]
            ev36 = "INSERT INTO audit_events (at, project_id, actor_user_id, actor_name, action, subject_type, subject_id, subject_name, changes_json) VALUES (?, 1, 1, 'admin', ?, ?, ?, 'x', ?)"
            db.execute(ev36, (T, "server.updated", "server", 1, '{"address":["a","b"]}'))
            db.execute(ev36, (T, "credential.updated", "credential", 9, '{"name":["a","b"]}'))
            db.execute(ev36, (T, "credential.updated", "credential", 9, '{"rotated":[false,true]}'))
            db.execute(ev36, (T, "server.host_key_changed", "server", 1, '{}'))
            approved_0036 = q0(db, "SELECT min(id) FROM run_approvals")[0][0]
            db.execute("UPDATE run_approvals SET decided_at = ? WHERE id = ?", (T, approved_0036))
        if sec.startswith("-- 0023 "):
            # A request made before 0023, to see what the migration makes of it.
            db.execute("INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (50, 1, 1, 'playbooks/ping.yml', 'legacy', 'Legacy', 1, ?, 1, ?)", (T, T))
            db.execute("INSERT INTO run_approvals (project_id, task_id, server_ids_json, status, requested_by, requester_name, created_at) VALUES (1, 50, '[2]', 'pending', 1, 'admin', ?)", (T,))
        if sec.startswith("-- 0024 "):
            # A schedule made before 0024, paused by a person, to see what the migration makes of it.
            db.execute("INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (51, 1, 1, 'playbooks/ping.yml', 'nightly', 'Nightly', 1, ?, 1, ?)", (T, T))
            db.execute("INSERT INTO task_schedules (id, project_id, task_id, name, cron_expr, enabled, created_by, created_at, updated_at) VALUES (1, 1, 51, 'Nightly', '0 2 * * *', 0, 1, ?, ?)", (T, T))
        if sec.startswith("-- 0034 "):
            # A review token issued before 0034, to see that it fails closed: it counts as having unknowns.
            db.execute("""INSERT INTO approval_reviews (approval_id, token, viewer_id, baseline_approval_id, live_binding_key, created_at, expires_at)
                          SELECT (SELECT min(id) FROM run_approvals), 'r_before_0034', (SELECT min(id) FROM users), NULL, 'k', ?, ?""", (T, T))
        if sec.startswith("-- 0032 "):
            # Before 0032: a guarded environment with a server, and an open one; schedules approved, pending and
            # never asked that need approval; one that does not; a pending run request, an approved one that never
            # started, and an approved one that started.
            db.execute("INSERT INTO environments (id, project_id, name, protected, require_approval, position) VALUES (90, 1, 'Guarded', 1, 1, 9)")
            db.execute("INSERT INTO environments (id, project_id, name, protected, require_approval, position) VALUES (91, 1, 'Open', 0, 0, 10)")
            db.execute("INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (90, 1, 90, 'guarded-1', 'local', '{}', ?)", (T,))
            db.execute("INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (91, 1, 91, 'open-1', 'local', '{}', ?)", (T,))
            db.execute("INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (90, 1, 1, 'playbooks/ping.yml', 'bound', 'Bound', 1, ?, 1, ?)", (T, T))
            sch = "INSERT INTO task_schedules (id, project_id, task_id, name, cron_expr, server_ids_json, enabled, next_run_at, created_by, created_at, updated_at) VALUES (?, 1, 90, ?, '0 2 * * *', ?, 1, ?, 1, ?, ?)"
            for sid, name, srv in ((90, "approved", "[90]"), (91, "pending", "[90]"), (92, "never asked", "[91, 90]"), (93, "open", "[91]")):
                db.execute(sch, (sid, name, srv, "2026-12-18T02:00:00Z", T, T))
            app = "INSERT INTO run_approvals (id, project_id, task_id, kind, task_version, schedule_id, server_ids_json, status, requested_by, requester_name, created_at, expires_at, run_id) VALUES (?, 1, 90, ?, 1, ?, '[90]', ?, 1, 'admin', ?, ?, ?)"
            db.execute(app, (900, "schedule", 90, "approved", T, T, None))
            db.execute(app, (901, "schedule", 91, "pending", T, T, None))
            db.execute(app, (902, "run", None, "pending", T, T, None))
            db.execute(app, (903, "run", None, "approved", T, T, None))
            db.execute(app, (904, "run", None, "approved", T, T, 1))
            db.execute("UPDATE task_schedules SET approval_id = 900 WHERE id = 90")
            db.execute("UPDATE task_schedules SET approval_id = 901 WHERE id = 91")
        db.executescript("BEGIN;\n" + sec + "\nCOMMIT;")
        assert q0(db, "PRAGMA foreign_key_check") == [], sec[:40]
        if sec.startswith("-- 0036 "):
            backfill_0036 = q0(db, f"SELECT action, subject_type, via, changed_by FROM target_changes WHERE audit_event_id > {audit_before_0036} ORDER BY id")
            unmarked_0036 = q0(db, "SELECT count(*) FROM run_approvals WHERE target_change_mark IS NULL")[0][0]
            # Made (and decided) in the same second as the edit: the edit counts as after, so the mark is before it.
            mark_0036 = q0(db, f"""SELECT a.target_change_mark < (SELECT min(id) FROM target_changes WHERE audit_event_id > {audit_before_0036})
                                   FROM run_approvals a WHERE a.id = {approved_0036}""")[0][0]
        if sec.startswith("-- 0037 "):
            unmarked_0037 = q0(db, "SELECT count(*) FROM run_approvals WHERE request_change_mark IS NULL")[0][0]
            # Made in the second of the edit: the edit counts as after its making too.
            mark_0037 = q0(db, f"""SELECT a.request_change_mark < (SELECT min(id) FROM target_changes WHERE audit_event_id > {audit_before_0036})
                                   FROM run_approvals a WHERE a.id = {approved_0036}""")[0][0]
            # An approval moves target_change_mark only; the request's own mark stays.
            db.execute(f"UPDATE run_approvals SET target_change_mark = 999 WHERE id = {approved_0036}")
            kept_0037 = q0(db, f"SELECT request_change_mark < 999 FROM run_approvals WHERE id = {approved_0036}")[0][0]
        if sec.startswith("-- 0034 "):
            # Read now: the request it is for goes with its task below.
            review_before_0034 = q0(db, "SELECT impact_key, unknown_count FROM approval_reviews WHERE token = 'r_before_0034'")
            try:
                db.execute("UPDATE approval_reviews SET unknown_count = -1 WHERE token = 'r_before_0034'")
                review_negative = "allowed"
            except sqlite3.IntegrityError as e:
                review_negative = str(e).split(":")[0]
        if sec.startswith("-- 0032 "):
            # Read now, then the rows made for it go, so the ids later checks expect are free again.
            upgraded_requests = q0(db, "SELECT id, status, legacy_cancel FROM run_approvals WHERE id >= 900 ORDER BY id")
            upgraded_schedules = q0(db, "SELECT id, enabled, hold_reason, legacy_hold, next_run_at, approval_id, in_force_approval_id FROM task_schedules WHERE id >= 90 ORDER BY id")
            try:
                db.execute("UPDATE run_approvals SET status = 'revoked', revoked_at = ? WHERE id = 900", (T,))
                revoked_no_note = None
            except sqlite3.IntegrityError as e:
                revoked_no_note = str(e).split(":")[0]
            db.execute("UPDATE run_approvals SET run_id = NULL WHERE id >= 900")
            db.execute("DELETE FROM task_schedules WHERE id >= 90")
            db.execute("DELETE FROM tasks WHERE id = 90")
            db.execute("DELETE FROM servers WHERE id IN (90, 91)")
            db.execute("DELETE FROM environments WHERE id IN (90, 91)")
    q = lambda sql, *a: db.execute(sql, a).fetchall()
    legacy = q("SELECT kind, task_version, created_at, expires_at FROM run_approvals WHERE task_id = 50")[0]
    assert legacy == ("run", None, T, "2026-12-07T02:15:04Z"), legacy
    db.execute("DELETE FROM tasks WHERE id = 50")
    legacy_left = q("SELECT count(*) FROM run_approvals")[0][0]
    def _refuses(sql, a=()):
        try: db.execute(sql, a)
        except sqlite3.IntegrityError as e: return str(e).split(":")[0]
        return None
    # 0024: a schedule made before keeps UTC, is not paused by mangest, and has no skip.
    old_schedule = q("SELECT time_zone, enabled, paused_reason, last_skip_at, last_skip_reason FROM task_schedules WHERE id = 1")[0]
    assert old_schedule == ("UTC", 0, "", None, ""), old_schedule
    sched = {
        "schedule with no time zone": _refuses("UPDATE task_schedules SET time_zone = '' WHERE id = 1"),
        "paused by mangest, with a reason": _refuses("UPDATE task_schedules SET paused_reason = 'Paused because admin is disabled.' WHERE id = 1") or "allowed",
        "turned on with mangest's reason kept": _refuses("UPDATE task_schedules SET enabled = 1 WHERE id = 1"),
        "turned on, the reason cleared": _refuses("UPDATE task_schedules SET enabled = 1, paused_reason = '' WHERE id = 1") or "allowed",
        "a skip recorded": _refuses("UPDATE task_schedules SET last_skip_at = ?, last_skip_reason = 'late' WHERE id = 1", (T,)) or "allowed",
    }
    assert list(sched.values()) == ["CHECK constraint failed", "allowed", "CHECK constraint failed", "allowed", "allowed"], sched
    db.execute("DELETE FROM tasks WHERE id = 51")
    db.execute("UPDATE sqlite_sequence SET seq = 0 WHERE name = 'tasks'")  # the checks below expect the next task to be 1

    out = {}
    out["tables"] = [r[0] for r in q("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")]
    out["foreign_key_check"] = q("PRAGMA foreign_key_check")
    out["integrity_check"] = q("PRAGMA integrity_check")[0][0]
    out["servers kept"] = q("SELECT id, name, project_id, environment_id, origin, status FROM servers ORDER BY id")
    out["groups moved"] = q("SELECT server_id, name FROM server_groups ORDER BY 1, 2")
    out["run kept"] = q("SELECT id, project_id, started_by, started_by_user_id FROM runs") + q("SELECT run_id, server_name, status, environment FROM run_servers")
    db.execute("INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 'new-one', 'local', '{}', ?)", (T,))
    out["deleted id 5 is not reused"] = q("SELECT id FROM servers WHERE name = 'new-one'")[0][0]
    db.execute("INSERT INTO repositories (project_id, name, url, branch, commit_hash, synced_at, created_by, created_at) VALUES (1, 'ops', '/tmp/y', 'main', 'def', ?, 1, ?)", (T, T))
    out["new repository id"] = q("SELECT id, writable, sync_status FROM repositories WHERE name = 'ops'")[0]

    # The wall: a second project with its own environment and repository.
    db.execute("INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (2, 'field', 'Field sites', 1, ?)", (T,))
    db.execute("INSERT INTO environments (id, project_id, name, protected) VALUES (10, 2, 'production', 1)")
    db.execute("INSERT INTO servers (id, project_id, environment_id, name, connection, test_json, created_at) VALUES (10, 2, 10, 'field-1', 'local', '{}', ?)", (T,))
    db.execute("INSERT INTO repositories (id, project_id, name, url, branch, commit_hash, synced_at, created_by, created_at) VALUES (20, 2, 'samples', '/tmp/z', 'main', 'aaa', ?, 1, ?)", (T, T))
    out["same repository name in two projects"] = q("SELECT count(*) FROM repositories WHERE name = 'samples'")[0][0]
    out["same server name in two projects"] = _refuses("INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at) VALUES (2, 10, 'web-1', 'local', '{}', ?)", (T,)) or "allowed"
    out["same server name twice in one project"] = _refuses("INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 1, 'web-1', 'local', '{}', ?)", (T,))
    out["server in project 1 with project 2's environment"] = _refuses("INSERT INTO servers (project_id, environment_id, name, connection, test_json, created_at) VALUES (1, 10, 'x1', 'local', '{}', ?)", (T,))
    task = "INSERT INTO tasks (project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (?, ?, 'playbooks/ping.yml', ?, 'Ping', 1, ?, 1, ?)"
    out["task in project 1 on project 2's repository"] = _refuses(task, (1, 20, "bad", T, T))
    db.execute(task, (1, 1, "ping", T, T))
    out["inventory file in project 1 on project 2's repository"] = _refuses("INSERT INTO inventory_sources (project_id, repository_id, path, environment_id, created_by, created_at) VALUES (1, 20, 'hosts.ini', 1, 1, ?)", (T,))
    db.execute("INSERT INTO inventory_sources (id, project_id, repository_id, path, environment_id, created_by, created_at) VALUES (5, 1, 1, 'inventories/prod.ini', 1, 1, ?)", (T,))
    out["same inventory file followed twice"] = _refuses("INSERT INTO inventory_sources (project_id, repository_id, path, environment_id, created_by, created_at) VALUES (1, 1, 'inventories/prod.ini', 1, 1, ?)", (T,))
    out["inventory server without a source"] = _refuses("INSERT INTO servers (project_id, environment_id, name, origin, connection, test_json, created_at) VALUES (1, 1, 'x2', 'inventory', 'local', '{}', ?)", (T,))
    out["inventory server with project 2's project id"] = _refuses("INSERT INTO servers (project_id, environment_id, name, origin, inventory_source_id, connection, test_json, created_at) VALUES (2, 10, 'x3', 'inventory', 5, 'local', '{}', ?)", (T,))
    db.execute("INSERT INTO servers (project_id, environment_id, name, origin, inventory_source_id, connection, address, test_json, created_at) VALUES (1, 1, 'web-5', 'inventory', 5, 'ssh', '192.0.2.14', '{}', ?)", (T,))
    out["inventory server"] = q("SELECT name, origin, in_inventory, status FROM servers WHERE name = 'web-5'")[0]
    field = "INSERT INTO task_fields (task_id, position, variable, label, kind) VALUES (1, ?, ?, 'x', ?)"
    db.execute(field, (0, "reboot", "yes_no"))
    out["field named ansible_user"] = _refuses(field, (1, "ansible_user", "text"))
    out["field named mangest_x"] = _refuses(field, (2, "mangest_x", "text"))
    out["field named ansiblex (allowed)"] = _refuses(field, (3, "ansiblex", "text")) or "allowed"
    out["field of kind 'password'"] = _refuses(field, (4, "pw", "password"))
    # Groups: a set of people handed a project (with a role) or a task.
    for uid, name in ((2, "sari"), (3, "budi"), (4, "tono")):
        db.execute("INSERT INTO users (id, email, display_name, created_at) VALUES (?, ?, ?, ?)", (uid, name + "@example.test", name, T))
    db.execute("INSERT INTO user_groups (id, slug, name, created_by, created_at) VALUES (1, 'field-techs', 'Field technicians', 1, ?), (2, 'dba', 'Database team', 1, ?)", (T, T))
    db.execute("INSERT INTO user_group_members (group_id, user_id, added_by, added_at) VALUES (1, 2, 1, ?), (2, 4, 1, ?)", (T, T))
    db.execute("INSERT INTO project_members (project_id, user_id, role, added_by, added_at) VALUES (1, 3, 'viewer', 1, ?), (1, 4, 'operator', 1, ?)", (T, T))
    db.execute("INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 1, 'viewer', 1, ?)", (T,))
    grant = "INSERT INTO task_groups (project_id, task_id, group_id, added_by, added_at) VALUES (?, ?, ?, 1, ?)"
    out["task handed to a group that is not in the project"] = _refuses(grant, (1, 1, 2, T))
    out["task handed over under another project's id"] = _refuses(grant, (2, 1, 1, T))
    db.execute(grant, (1, 1, 1, T))
    # The two questions every request asks. They are the whole access rule.
    ROLE = """SELECT max(n) FROM (
        SELECT CASE role WHEN 'admin' THEN 3 WHEN 'operator' THEN 2 ELSE 1 END n FROM project_members WHERE project_id = :p AND user_id = :u
        UNION ALL SELECT CASE pg.role WHEN 'admin' THEN 3 WHEN 'operator' THEN 2 ELSE 1 END FROM project_groups pg
                  JOIN user_group_members m ON m.group_id = pg.group_id WHERE pg.project_id = :p AND m.user_id = :u)"""
    IN_GROUP = "SELECT EXISTS (SELECT 1 FROM task_groups tg JOIN user_group_members m ON m.group_id = tg.group_id WHERE tg.task_id = :t AND m.user_id = :u)"
    def may_run(u, t=1):
        role = db.execute(ROLE, {"p": 1, "u": u}).fetchone()[0] or 0
        handed = db.execute(IN_GROUP, {"t": t, "u": u}).fetchone()[0]
        access = db.execute("SELECT run_access FROM tasks WHERE id = ?", (t,)).fetchone()[0]
        return role, bool(role == 3 or (role and handed) or (access == "operators" and role >= 2))
    out["sari (viewer through her group, task handed to it): role, may run"] = may_run(2)
    out["budi (viewer, in no group): role, may run"] = may_run(3)
    out["tono (operator): role, may run"] = may_run(4)
    db.execute("UPDATE tasks SET run_access = 'groups' WHERE id = 1")
    out["same task set to groups only, tono (operator): role, may run"] = may_run(4)
    out["same task set to groups only, sari: role, may run"] = may_run(2)
    out["run_access 'everyone'"] = _refuses("UPDATE tasks SET run_access = 'everyone' WHERE id = 1")
    out["group role 'root'"] = _refuses("INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 2, 'root', 1, ?)", (T,))
    db.execute("DELETE FROM project_groups WHERE project_id = 1 AND group_id = 1")
    out["group taken out of the project: its tasks left, sari's role, may run"] = (q("SELECT count(*) FROM task_groups")[0][0],) + may_run(2)
    db.execute("INSERT INTO project_groups (project_id, group_id, role, added_by, added_at) VALUES (1, 1, 'operator', 1, ?)", (T,)); db.execute(grant, (1, 1, 1, T))
    db.execute("DELETE FROM user_groups WHERE id = 1")
    out["group deleted: members, project roles, tasks left"] = (q("SELECT count(*) FROM user_group_members WHERE group_id = 1")[0][0], q("SELECT count(*) FROM project_groups WHERE group_id = 1")[0][0], q("SELECT count(*) FROM task_groups")[0][0])
    out["role 'root'"] = _refuses("INSERT INTO project_members (project_id, user_id, role, added_by, added_at) VALUES (2, 1, 'root', 1, ?)", (T,))
    out["server status 'python_missing' (folded into failed)"] = _refuses("UPDATE servers SET status = 'python_missing' WHERE id = 1")
    out["server status 'attention'"] = _refuses("UPDATE servers SET status = 'attention' WHERE id = 1")
    out["run server status 'stopped'"] = _refuses("UPDATE run_servers SET status = 'stopped' WHERE run_id = 1") or "allowed"
    db.execute("DELETE FROM servers WHERE name = 'web-1'")
    out["groups go with a deleted server"] = q("SELECT count(*) FROM server_groups WHERE server_id = 1")[0][0]
    out["past run keeps the deleted server"] = q("SELECT server_id, server_name FROM run_servers WHERE run_id = 1")[0]
    # Environments are named freely; a project's admins may be allowed to keep groups of their own.
    out["environment with a free name"] = _refuses("INSERT INTO environments (project_id, name, protected, position) VALUES (1, 'Client A, live (EU)', 1, 5)") or "allowed"
    out["same environment name in another case"] = _refuses("INSERT INTO environments (project_id, name) VALUES (1, 'client a, LIVE (eu)')")
    out["same environment name in another project"] = _refuses("INSERT INTO environments (project_id, name) VALUES (2, 'Client A, live (EU)')") or "allowed"
    out["delegation is off unless the owner turns it on"] = q("SELECT admins_manage_groups FROM projects ORDER BY id")
    out["delegation value 2"] = _refuses("UPDATE projects SET admins_manage_groups = 2 WHERE id = 1")
    db.execute("INSERT INTO user_groups (slug, name, created_by, created_at, project_id) VALUES ('night-shift', 'Night shift', 1, ?, 2)", (T,))
    out["shared groups, and groups of project 2"] = (q("SELECT count(*) FROM user_groups WHERE project_id IS NULL")[0][0], q("SELECT slug FROM user_groups WHERE project_id = 2"))
    out["group of a project that does not exist"] = _refuses("INSERT INTO user_groups (slug, name, created_by, created_at, project_id) VALUES ('x', 'x', 1, ?, 999)", (T,))
    # Slice 3: a task read from a file has no person behind it; its versions are kept.
    db.execute("INSERT INTO tasks (project_id, repository_id, playbook, slug, name, origin, source_path, created_by, created_at, updated_by, updated_at) VALUES (1, 1, 'playbooks/ping.yml', 'from-file', 'From a file', 'file', '.mangest/tasks/from-file.yml', NULL, ?, NULL, ?)", (T, T))
    out["file task with no person"] = q("SELECT slug, origin, version, created_by FROM tasks WHERE slug = 'from-file'")[0]
    ver = "INSERT INTO task_versions (task_id, version, definition_json, saved_by, saved_at) VALUES (?, ?, '{}', ?, ?)"
    db.execute(ver, (1, 1, 1, T))
    out["same version twice"] = _refuses(ver, (1, 1, 1, T))
    out["version 0"] = _refuses(ver, (1, 0, 1, T))
    out["origin 'git'"] = _refuses("UPDATE tasks SET origin = 'git' WHERE id = 1")
    out["task_files 2"] = _refuses("UPDATE repositories SET task_files = 2 WHERE id = 1")
    out["old run's task_version, inventory commit"] = q("SELECT task_id, task_version, inventory_repository_id, inventory_commit FROM runs WHERE id = 1")[0]
    db.execute("INSERT INTO tags (project_id, kind, ref_id, playbook, key, value) VALUES (1, 'repository', 1, '', 'team', 'ops'), (1, 'playbook', 1, 'playbooks/ping.yml', 'tier', '1')")
    out["mangest tag key refused"] = _refuses("INSERT INTO tags (project_id, kind, ref_id, playbook, key, value) VALUES (1, 'repository', 1, '', 'mangest:x', '')")
    db.execute("INSERT INTO playbook_notes (repository_id, playbook, description, updated_by, updated_at) VALUES (1, 'playbooks/ping.yml', 'Safe check.', 1, ?)", (T,))
    out["auto_tasks default on"] = q("SELECT auto_tasks FROM repositories WHERE id = 1")[0][0]
    db.execute("DELETE FROM tasks WHERE id = 1")
    out["versions go with a deleted task"] = q("SELECT count(*) FROM task_versions WHERE task_id = 1")[0][0]
    # 0023: a request pins the task's version and expires; one made before keeps no version.
    out["request made before 0023: kind, version, created, expires"] = legacy
    out["requests go with a deleted task"] = legacy_left
    out["schedule made before 0024: time_zone, enabled, paused_reason, last_skip_at, last_skip_reason"] = old_schedule
    for k, v in sched.items(): out["0024 " + k] = v
    db.execute(task, (1, 1, "pinned", T, T))
    pinned = q("SELECT id FROM tasks WHERE slug = 'pinned'")[0][0]
    appr = "INSERT INTO run_approvals (project_id, task_id, kind, task_version, schedule_id, server_ids_json, status, requested_by, requester_name, created_at, expires_at) VALUES (1, ?, ?, ?, ?, '[2]', ?, 1, 'admin', ?, ?)"
    out["request of kind 'deploy'"] = _refuses(appr, (pinned, "deploy", 1, None, "pending", T, T))
    out["schedule request without a schedule"] = _refuses(appr, (pinned, "schedule", 1, None, "pending", T, T))
    out["run request naming a schedule"] = _refuses(appr, (pinned, "run", 1, 4, "pending", T, T))
    out["task version 0"] = _refuses(appr, (pinned, "run", 0, None, "pending", T, T))
    out["status 'expired'"] = _refuses(appr, (pinned, "run", 1, None, "expired", T, T)) or "allowed"
    out["schedule request outlives its schedule"] = _refuses(appr, (pinned, "schedule", 1, 999, "cancelled", T, T)) or "allowed"
    assert [out[k] for k in ("request of kind 'deploy'", "schedule request without a schedule", "run request naming a schedule", "task version 0", "status 'expired'", "schedule request outlives its schedule")] == ["CHECK constraint failed"] * 4 + ["allowed"] * 2
    # 0026: a request keeps the commit it was made at; one that names none has ''.
    out["0026 commit of a request that names none"] = q("SELECT DISTINCT commit_hash FROM run_approvals")
    assert out["0026 commit of a request that names none"] == [("",)], out["0026 commit of a request that names none"]
    # 0027: every ssh server there before is marked for the upgrade to look at once, with no key fields yet.
    out["0027 ssh servers marked for the host-key upgrade"] = q("SELECT DISTINCT connection, host_key_upgrade, host_key_type, host_key_address, host_key_port FROM servers WHERE connection = 'ssh' AND id <= 4")
    assert out["0027 ssh servers marked for the host-key upgrade"] == [("ssh", 1, "", "", 0)], out["0027 ssh servers marked for the host-key upgrade"]
    out["0027 upgrade flag 2"] = _refuses("UPDATE servers SET host_key_upgrade = 2 WHERE name = 'db-1'")
    assert out["0027 upgrade flag 2"] == "CHECK constraint failed", out["0027 upgrade flag 2"]
    # 0028: every repository there before is marked for the git host-key upgrade; no git host key exists yet.
    out["0028 repositories marked for the git host-key upgrade"] = q("SELECT DISTINCT host_key_upgrade FROM repositories WHERE id = 1")
    assert out["0028 repositories marked for the git host-key upgrade"] == [(1,)], out["0028 repositories marked for the git host-key upgrade"]
    out["0028 git host keys after the migration"] = q("SELECT count(*) FROM git_host_keys")[0][0]
    assert out["0028 git host keys after the migration"] == 0
    gk = "INSERT INTO git_host_keys (project_id, address, port, trusted, key_type, fingerprint) VALUES (1, ?, ?, ?, 'ssh-ed25519', ?)"
    out["0028 a git host key"] = _refuses(gk, ("github.com", 22, 1, "SHA256:abc")) or "allowed"
    out["0028 the same address and port twice"] = _refuses(gk, ("github.com", 22, 0, "SHA256:def"))
    out["0028 port 0"] = _refuses(gk, ("github.com", 0, 1, "SHA256:abc"))
    out["0028 trusted 2"] = _refuses(gk, ("gitlab.com", 22, 2, "SHA256:abc"))
    out["0028 a fingerprint that is not SHA256"] = _refuses(gk, ("gitlab.com", 22, 1, "MD5:ab"))
    out["0028 upgrade flag 2"] = _refuses("UPDATE repositories SET host_key_upgrade = 2 WHERE id = 1")
    assert [out[k] for k in ("0028 a git host key", "0028 the same address and port twice", "0028 port 0", "0028 trusted 2", "0028 a fingerprint that is not SHA256", "0028 upgrade flag 2")] == ["allowed", "UNIQUE constraint failed"] + ["CHECK constraint failed"] * 4, out
    # 0029: a standard is one row per task, gone with its task; no result is kept.
    db.execute("INSERT INTO tasks (id, project_id, repository_id, playbook, slug, name, created_by, created_at, updated_by, updated_at) VALUES (52, 1, 1, 'playbooks/ping.yml', 'clock', 'Clock', 1, ?, 1, ?)", (T, T))
    ts = "INSERT INTO task_standards (task_id, marked_by, marked_at) VALUES (?, 1, ?)"
    out["0029 a standard"] = _refuses(ts, (52, T)) or "allowed"
    out["0029 the same task twice"] = _refuses(ts, (52, T))
    out["0029 a task that does not exist"] = _refuses(ts, (999, T))
    db.execute("DELETE FROM tasks WHERE id = 52")
    out["0029 standards left after the task is deleted"] = q("SELECT count(*) FROM task_standards")[0][0]
    assert [out[k] for k in ("0029 a standard", "0029 the same task twice", "0029 a task that does not exist", "0029 standards left after the task is deleted")] == ["allowed", "UNIQUE constraint failed", "FOREIGN KEY constraint failed", 0], out
    # 0030: servers there before have no facts; facts are one JSON value or NULL.
    out["0030 facts of the servers there before"] = q("SELECT DISTINCT facts_json FROM servers")
    assert q("SELECT count(*) FROM servers")[0][0] > 0
    assert out["0030 facts of the servers there before"] == [(None,)], out["0030 facts of the servers there before"]
    out["0030 facts as JSON"] = _refuses("UPDATE servers SET facts_json = '{\"collected_at\": \"2026-12-13T06:00:41Z\"}' WHERE id = (SELECT min(id) FROM servers)") or "allowed"
    out["0030 facts that are not JSON"] = _refuses("UPDATE servers SET facts_json = 'Ubuntu 22.04' WHERE id = (SELECT min(id) FROM servers)")
    out["0030 facts cleared"] = _refuses("UPDATE servers SET facts_json = NULL WHERE id = (SELECT min(id) FROM servers)") or "allowed"
    assert [out[k] for k in ("0030 facts as JSON", "0030 facts that are not JSON", "0030 facts cleared")] == ["allowed", "CHECK constraint failed", "allowed"], out
    # 0031: no server or git host from before has changed, and none says who confirmed it.
    out["0031 servers there before"] = q("SELECT DISTINCT host_key_changed_fingerprint, host_key_changed_at, host_key_kept_at, host_key_confirmed_at, host_key_confirmed_by FROM servers")
    assert out["0031 servers there before"] == [("", None, None, None, None)], out["0031 servers there before"]
    out["0031 a changed fingerprint"] = _refuses("UPDATE servers SET host_key_changed_fingerprint = 'SHA256:x', host_key_changed_type = 'ssh-ed25519', host_key_changed_at = ? WHERE id = (SELECT min(id) FROM servers)", (T,)) or "allowed"
    out["0031 a changed fingerprint that is not one"] = _refuses("UPDATE servers SET host_key_changed_fingerprint = 'abc' WHERE id = (SELECT min(id) FROM servers)")
    out["0031 confirmed by nobody known"] = _refuses("UPDATE servers SET host_key_confirmed_by = 999 WHERE id = (SELECT min(id) FROM servers)")
    assert [out[k] for k in ("0031 a changed fingerprint", "0031 a changed fingerprint that is not one", "0031 confirmed by nobody known")] == ["allowed", "CHECK constraint failed", "FOREIGN KEY constraint failed"], out
    # 0032 (owner ruling 1A, finding H6): every open request is cancelled and flagged; a started approved run is kept.
    out["0032 requests after"] = upgraded_requests
    assert out["0032 requests after"] == [(900, "approved", 0), (901, "cancelled", 1), (902, "cancelled", 1), (903, "cancelled", 1), (904, "approved", 0)], out["0032 requests after"]
    # Every schedule that needs approval holds, approved, pending or never asked; enabled is untouched; the
    # request links survive the table rebuild; the open schedule is untouched.
    out["0032 schedules after"] = upgraded_schedules
    assert out["0032 schedules after"] == [(90, 1, "legacy_approval", 1, None, 900, None), (91, 1, "legacy_approval", 1, None, 901, None),
        (92, 1, "legacy_approval", 1, None, None, None), (93, 1, "", 0, "2026-12-18T02:00:00Z", None, None)], out["0032 schedules after"]
    out["0032 repositories start with no complete sync"] = q("SELECT DISTINCT inputs_commit FROM repositories")
    assert out["0032 repositories start with no complete sync"] == [("",)], out["0032 repositories start with no complete sync"]
    snap = "INSERT INTO revision_snapshots (project_id, repository_id, commit_hash, token, digest, state, created_at, released_at) VALUES (1, 1, ?, ?, 'd', ?, ?, ?)"
    out["0032 a ready snapshot"] = _refuses(snap, ("a" * 40, "0" * 32, "ready", T, None)) or "allowed"
    out["0032 a second ready snapshot of one commit"] = _refuses(snap, ("a" * 40, "1" * 32, "ready", T, None))
    out["0032 a released snapshot with no time"] = _refuses(snap, ("a" * 40, "2" * 32, "released", T, None))
    out["0032 a token that is not hex"] = _refuses(snap, ("b" * 40, "z" * 32, "ready", T, None))
    out["0032 revoked with no note"] = revoked_no_note
    assert [out[k] for k in ("0032 a ready snapshot", "0032 a second ready snapshot of one commit", "0032 a released snapshot with no time",
        "0032 a token that is not hex", "0032 revoked with no note")] == ["allowed", "UNIQUE constraint failed"] + ["CHECK constraint failed"] * 3, out
    # 0033: every environment keeps D12 (second_person) and every existing approval counts as independent; a
    # schedule is not running its fallback. Only the two review words, and 0 or 1, are allowed.
    out["0033 defaults"] = (q("SELECT DISTINCT review_by FROM environments"), q("SELECT DISTINCT independent FROM run_approvals"),
        q("SELECT count(*) FROM task_schedules WHERE running_fallback <> 0"))
    assert out["0033 defaults"] == ([("second_person",)], [(1,)], [(0,)]), out["0033 defaults"]
    out["0033 review by self"] = _refuses("UPDATE environments SET review_by = 'self' WHERE id = (SELECT min(id) FROM environments)") or "allowed"
    out["0033 review by anyone"] = _refuses("UPDATE environments SET review_by = 'anyone' WHERE id = (SELECT min(id) FROM environments)")
    out["0033 independent 2"] = _refuses("UPDATE run_approvals SET independent = 2 WHERE id = (SELECT min(id) FROM run_approvals)")
    out["0033 running_fallback 2"] = _refuses("""INSERT INTO task_schedules (project_id, task_id, name, cron_expr, running_fallback, created_at, updated_at)
        SELECT project_id, id, 'fallback 2', '0 2 * * *', 2, ?1, ?1 FROM tasks ORDER BY id LIMIT 1""", (T,))
    assert [out[k] for k in ("0033 review by self", "0033 review by anyone", "0033 independent 2", "0033 running_fallback 2")] == \
        ["allowed"] + ["CHECK constraint failed"] * 3, out
    # 0034: a token from before keeps no fingerprint and counts as having unknowns, so approving with it needs
    # accept_unknown and its comparison never matches; a count below 0 is refused.
    out["0034 a token from before"] = review_before_0034
    assert out["0034 a token from before"] == [("", 1)], out["0034 a token from before"]
    out["0034 unknown_count -1"] = review_negative
    assert out["0034 unknown_count -1"] == "CHECK constraint failed", out["0034 unknown_count -1"]
    # 0035: a run recorded before has no evidence, and none is made up for it. A row is one per run, names one of
    # the three triggers, has a schedule exactly when a schedule started it, keeps JSON only, and goes with its run.
    out["0035 runs from before with evidence"] = q("SELECT count(*) FROM run_evidence")[0][0]
    assert out["0035 runs from before with evidence"] == 0, out["0035 runs from before with evidence"]
    ev = "INSERT INTO run_evidence (run_id, trigger, schedule_id, manifest_json, execution_json, created_at) VALUES (?, ?, ?, ?, ?, ?)"
    out["0035 a person's run"] = _refuses(ev, (1, "person", None, '{"v": 1}', "", T)) or "allowed"
    out["0035 a second row for the run"] = _refuses(ev, (1, "person", None, '{"v": 1}', "", T))
    out["0035 a webhook trigger"] = _refuses("UPDATE run_evidence SET trigger = 'webhook' WHERE run_id = 1")
    out["0035 a schedule with no schedule"] = _refuses("UPDATE run_evidence SET trigger = 'schedule' WHERE run_id = 1")
    out["0035 a person's run with a schedule"] = _refuses("UPDATE run_evidence SET schedule_id = 7 WHERE run_id = 1")
    out["0035 a manifest that is not JSON"] = _refuses("UPDATE run_evidence SET manifest_json = 'nope' WHERE run_id = 1")
    out["0035 an execution that is not JSON"] = _refuses("UPDATE run_evidence SET execution_json = 'nope' WHERE run_id = 1")
    out["0035 an execution recorded"] = _refuses("UPDATE run_evidence SET execution_json = '{\"v\": 1}' WHERE run_id = 1") or "allowed"
    out["0035 a run that does not exist"] = _refuses(ev, (999, "person", None, '{}', "", T))
    assert [out[k] for k in ("0035 a person's run", "0035 a second row for the run", "0035 a webhook trigger", "0035 a schedule with no schedule",
        "0035 a person's run with a schedule", "0035 a manifest that is not JSON", "0035 an execution that is not JSON",
        "0035 an execution recorded", "0035 a run that does not exist")] == \
        ["allowed", "UNIQUE constraint failed"] + ["CHECK constraint failed"] * 5 + ["allowed", "FOREIGN KEY constraint failed"], out
    db.execute("DELETE FROM run_servers WHERE run_id = 1")
    db.execute("UPDATE run_approvals SET run_id = NULL WHERE run_id = 1")
    db.execute("UPDATE task_schedules SET last_run_id = NULL WHERE last_run_id = 1")
    db.execute("DELETE FROM runs WHERE id = 1")
    out["0035 evidence after its run is deleted"] = q("SELECT count(*) FROM run_evidence")[0][0]
    assert out["0035 evidence after its run is deleted"] == 0, out["0035 evidence after its run is deleted"]
    # 0036: the trail's target changes are recorded, a rename and a host key seen to differ are not; every request has
    # a mark; an approval in the same second as a change leaves the change in the window. A person's change names a
    # person, and only servers, followed files and credentials are subjects.
    out["0036 from the trail"] = backfill_0036
    assert out["0036 from the trail"] == [("server.updated", "server", "person", 1), ("credential.updated", "credential", "person", 1)], out["0036 from the trail"]
    out["0036 requests with no mark"] = unmarked_0036
    assert out["0036 requests with no mark"] == 0, out["0036 requests with no mark"]
    out["0036 a change in the second of the approval is after it"] = mark_0036
    assert out["0036 a change in the second of the approval is after it"] == 1, out["0036 a change in the second of the approval is after it"]
    tc = "INSERT INTO target_changes (project_id, at, changed_by, changed_by_name, via, action, subject_type, subject_id) VALUES (1, ?, ?, ?, ?, ?, ?, 1)"
    out["0036 mangest for nobody"] = _refuses(tc, (T, None, "mangest", "mangest", "server.updated", "server")) or "allowed"
    out["0036 a person's change with no person"] = _refuses(tc, (T, None, "mangest", "person", "server.updated", "server"))
    out["0036 a task as a subject"] = _refuses(tc, (T, 1, "admin", "person", "task.updated", "task"))
    out["0036 another way"] = _refuses(tc, (T, 1, "admin", "webhook", "server.updated", "server"))
    assert [out[k] for k in ("0036 mangest for nobody", "0036 a person's change with no person", "0036 a task as a subject", "0036 another way")] == \
        ["allowed"] + ["CHECK constraint failed"] * 3, out
    # 0037: every request has a mark of its making, before a change in the same second, apart from the approval's.
    out["0037 requests with no request mark, the change in its second after it, kept apart"] = (unmarked_0037, mark_0037, kept_0037)
    assert out["0037 requests with no request mark, the change in its second after it, kept apart"] == (0, 1, 1), out
    # 0042: structured control evidence reports, observations, exceptions and references.
    db.execute(task, (2, 20, "p2-check", T, T))
    p2_task = q("SELECT id FROM tasks WHERE slug = 'p2-check'")[0][0]
    p1_srv = q("SELECT min(id) FROM servers WHERE project_id = 1")[0][0]
    p2_srv = q("SELECT min(id) FROM servers WHERE project_id = 2")[0][0]
    db.execute("""INSERT INTO runs (id, project_id, repository_id, task_id, task_version, playbook, arguments_json, dry_run,
                  tags_json, skip_tags_json, timeout_seconds, status, reason, message, notes_json, commit_hash,
                  used_last_commit, ansible_version, started_by, started_at, finished_at)
                  VALUES (42, 1, 1, ?, 1, 'playbooks/ping.yml', '{}', 0, '[]', '[]', 1800, 'succeeded', NULL, 'ok', '[]',
                  'abc', 0, '2.21', 'admin', ?, ?)""", (pinned, T, T))
    rep = """INSERT INTO evidence_reports (project_id, run_id, task_id, task_version, commit_hash, server_id, server_name,
             dry_run, observed_at, status, reason, size_bytes) VALUES (?, 42, ?, 1, 'abc', ?, 'db-1', 0, ?, ?, ?, ?)"""
    out["0042 cross-project task in report"] = _refuses(rep, (1, p2_task, p1_srv, T, "accepted", "", 10))
    out["0042 status outside list"] = _refuses(rep, (1, pinned, p1_srv, T, "compliant", "", 10))
    out["0042 reason outside list"] = _refuses(rep, (1, pinned, p1_srv, T, "rejected", "bad_magic", 10))
    out["0042 rejected without reason"] = _refuses(rep, (1, pinned, p1_srv, T, "rejected", "", 10))
    out["0042 accepted with reason"] = _refuses(rep, (1, pinned, p1_srv, T, "accepted", "too_large", 10))
    out["0042 size 8388609"] = _refuses(rep, (1, pinned, p1_srv, T, "accepted", "", 8388609))
    out["0042 accepted at 8388608"] = _refuses(rep, (1, pinned, p1_srv, T, "accepted", "", 8388608)) or "allowed"
    rep_id = q("SELECT id FROM evidence_reports WHERE run_id = 42")[0][0]
    obs = "INSERT INTO control_observations (report_id, control_id, outcome, observed, expected) VALUES (?, 'c1', ?, 'no', 'no')"
    out["0042 outcome outside list"] = _refuses(obs, (rep_id, "passed"))
    out["0042 valid observation"] = _refuses(obs, (rep_id, "met")) or "allowed"
    exc = """INSERT INTO control_exceptions (project_id, task_id, control_id, server_id, reason, owner_user_id,
             expires_at, created_by, created_at) VALUES (?, ?, 'c1', ?, 'legacy client', 1, '2026-12-30T00:00:00Z', 1, ?)"""
    out["0042 cross-project server in exception"] = _refuses(exc, (1, pinned, p2_srv, T))
    out["0042 cross-project task in exception"] = _refuses(exc, (1, p2_task, p1_srv, T))
    out["0042 open exception"] = _refuses(exc, (1, pinned, p1_srv, T)) or "allowed"
    out["0042 second open exception"] = _refuses(exc, (1, pinned, p1_srv, T))
    ref = """INSERT INTO control_references (project_id, task_id, control_id, source, edition, profile, reference,
             status, review_note, reviewed_by, reviewed_at) VALUES (?, ?, 'c1', 'CIS', 'v1', 'L1', '1.1', ?, ?, ?, ?)"""
    out["0042 cross-project task in reference"] = _refuses(ref, (1, p2_task, "unverified", "", None, None))
    out["0042 reviewed without reviewer"] = _refuses(ref, (1, pinned, "reviewed", "checked", None, T))
    out["0042 reviewed without time"] = _refuses(ref, (1, pinned, "reviewed", "checked", 1, None))
    out["0042 reviewed without note"] = _refuses(ref, (1, pinned, "reviewed", "", 1, T))
    out["0042 reviewed complete"] = _refuses(ref, (1, pinned, "reviewed", "checked pdf", 1, T)) or "allowed"
    assert [out[k] for k in (
        "0042 cross-project task in report",
        "0042 status outside list",
        "0042 reason outside list",
        "0042 rejected without reason",
        "0042 accepted with reason",
        "0042 size 8388609",
        "0042 accepted at 8388608",
        "0042 outcome outside list",
        "0042 valid observation",
        "0042 cross-project server in exception",
        "0042 cross-project task in exception",
        "0042 open exception",
        "0042 second open exception",
        "0042 cross-project task in reference",
        "0042 reviewed without reviewer",
        "0042 reviewed without time",
        "0042 reviewed without note",
        "0042 reviewed complete",
    )] == [
        "FOREIGN KEY constraint failed",
        "CHECK constraint failed",
        "CHECK constraint failed",
        "CHECK constraint failed",
        "CHECK constraint failed",
        "CHECK constraint failed",
        "allowed",
        "CHECK constraint failed",
        "allowed",
        "FOREIGN KEY constraint failed",
        "FOREIGN KEY constraint failed",
        "allowed",
        "UNIQUE constraint failed",
        "FOREIGN KEY constraint failed",
        "CHECK constraint failed",
        "CHECK constraint failed",
        "CHECK constraint failed",
        "allowed",
    ], out
    db.execute("DELETE FROM runs WHERE id = 42")
    out["0042 reports and observations after run deleted"] = (
        q("SELECT count(*) FROM evidence_reports WHERE run_id = 42")[0][0],
        q("SELECT count(*) FROM control_observations WHERE report_id = ?", rep_id)[0][0],
    )
    assert out["0042 reports and observations after run deleted"] == (0, 0), out["0042 reports and observations after run deleted"]
    out["foreign_key_check after"] = q("PRAGMA foreign_key_check")
    for k, v in out.items(): print(f"{k}: {v}")
