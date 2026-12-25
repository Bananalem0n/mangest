-- What a run was started from and with (docs/api-execution.md, section 21,
-- proposed, stage S4 evidence).
--
-- One row per run recorded from this version on, written in the same
-- transaction as the run itself, so a run is never recorded without it. A
-- run recorded before has none, and its evidence says so: nothing is made up
-- for it.
--
-- trigger: what started the run: a person's start (person), a second
-- person's approval of a request (approval), or a schedule (schedule).
-- schedule_id: the schedule a start was of. No foreign key: a schedule may
-- be deleted, and manifest_json keeps its name.
-- manifest_json: who asked, who approved, whom the run ran as, the revision,
-- the inputs and the servers as mangest held them when it recorded the run.
-- Never a secret: a credential is named with its value version only, a key
-- file only as set or not set, a value only by its name.
-- execution_json: what mangest gave Ansible, written immediately before
-- Ansible's process starts. '' when the run ended before that, so nothing
-- of the run reached Ansible.
CREATE TABLE run_evidence (
	run_id         INTEGER PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
	trigger        TEXT    NOT NULL CHECK (trigger IN ('person', 'approval', 'schedule')),
	schedule_id    INTEGER,
	manifest_json  TEXT    NOT NULL CHECK (json_valid(manifest_json)),
	execution_json TEXT    NOT NULL DEFAULT '' CHECK (execution_json = '' OR json_valid(execution_json)),
	created_at     TEXT    NOT NULL,
	CHECK ((trigger = 'schedule') = (schedule_id IS NOT NULL))
);
CREATE INDEX run_evidence_schedule ON run_evidence (schedule_id) WHERE schedule_id IS NOT NULL;
