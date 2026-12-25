---------------------------------------------------------------------------
-- 0007 Projects, who is in them, environments
---------------------------------------------------------------------------

-- A project is the wall between teams: servers, repositories, tasks and
-- runs each belong to exactly one. Projects are archived, never deleted, so
-- history always has a project to belong to.
CREATE TABLE projects (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	slug        TEXT    NOT NULL UNIQUE,
	name        TEXT    NOT NULL,
	description TEXT    NOT NULL DEFAULT '',
	created_by  INTEGER NOT NULL REFERENCES users (id),
	created_at  TEXT    NOT NULL,
	archived_at TEXT
);

-- admins_manage_groups = 1 is the owner's delegation: this project's admins
-- may make groups for the project and decide who is in them. Such a group
-- carries the project's id, and only that project can use it, so an admin
-- never changes access somewhere they cannot see. NULL is a shared group.
ALTER TABLE projects ADD COLUMN admins_manage_groups INTEGER NOT NULL DEFAULT 0 CHECK (admins_manage_groups IN (0, 1));
ALTER TABLE user_groups ADD COLUMN project_id INTEGER REFERENCES projects (id);
CREATE INDEX user_groups_by_project ON user_groups (project_id);

CREATE TABLE project_members (
	project_id INTEGER NOT NULL REFERENCES projects (id),
	user_id    INTEGER NOT NULL REFERENCES users (id),
	role       TEXT    NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
	added_by   INTEGER NOT NULL REFERENCES users (id),
	added_at   TEXT    NOT NULL,
	PRIMARY KEY (project_id, user_id)
) WITHOUT ROWID;
CREATE INDEX project_members_by_user ON project_members (user_id);

-- A group's role in a project. A person's role in a project is the highest
-- of their own row in project_members and the rows of the groups they are
-- in. Deleting a group takes its roles with it.
CREATE TABLE project_groups (
	project_id INTEGER NOT NULL REFERENCES projects (id),
	group_id   INTEGER NOT NULL REFERENCES user_groups (id) ON DELETE CASCADE,
	role       TEXT    NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
	added_by   INTEGER NOT NULL REFERENCES users (id),
	added_at   TEXT    NOT NULL,
	PRIMARY KEY (project_id, group_id)
) WITHOUT ROWID;
CREATE INDEX project_groups_by_group ON project_groups (group_id);

-- An environment is a name the project's admins choose freely ("Production",
-- "Client A, live", "lab") and one switch. protected = 1 means a run that
-- changes servers here must be confirmed with the extra tick. Names differ
-- by more than upper and lower case. UNIQUE (project_id, id) exists so other tables can
-- point at "this environment of this project" and the database refuses a
-- row that mixes two projects.
CREATE TABLE environments (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL REFERENCES projects (id),
	name       TEXT    NOT NULL COLLATE NOCASE,
	protected  INTEGER NOT NULL DEFAULT 0 CHECK (protected IN (0, 1)),
	position   INTEGER NOT NULL DEFAULT 0,
	UNIQUE (project_id, name),
	UNIQUE (project_id, id)
);

-- Everything slice 1 holds moves into one project, in one environment
-- called 'default'. It is not protected: mangest cannot know which of those
-- servers are production, and slice-1 clients send no confirmation. A new
-- project starts the same way, with one environment called 'default'.
INSERT INTO projects (id, slug, name, created_by, created_at)
VALUES (1, 'default', 'Default project', 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
INSERT INTO project_members (project_id, user_id, role, added_by, added_at)
VALUES (1, 1, 'admin', 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
INSERT INTO environments (id, project_id, name, protected, position)
VALUES (1, 1, 'default', 0, 0);
