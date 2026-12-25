package runs

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func decodeInput(t *testing.T, body string) (Input, error) {
	t.Helper()
	var in Input
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	return in, err
}

func TestValidateFillsDefaults(t *testing.T) {
	in, err := decodeInput(t, `{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [2, 1]}`)
	if err != nil {
		t.Fatal(err)
	}
	v, err := in.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if v.RepositoryID != 1 || v.Playbook != "playbooks/ping.yml" || !slices.Equal(v.ServerIDs, []int64{2, 1}) ||
		string(v.Arguments) != "{}" || v.DryRun || v.Tags == nil || v.SkipTags == nil || len(v.Tags) != 0 ||
		v.TimeoutSeconds != DefaultTimeoutSeconds || v.UseLastCommit {
		t.Errorf("defaults %+v", v)
	}
	in, err = decodeInput(t, `{"repository_id": 1, "playbook": "p.yml", "server_ids": [1], "arguments": {},
		"dry_run": true, "tags": ["a.b-c_1"], "skip_tags": ["x"], "timeout_seconds": 86400, "use_last_commit": true}`)
	if err != nil {
		t.Fatal(err)
	}
	if v, err = in.Validate(); err != nil {
		t.Fatal(err)
	}
	if string(v.Arguments) != "{}" || !v.DryRun || !slices.Equal(v.Tags, []string{"a.b-c_1"}) ||
		!slices.Equal(v.SkipTags, []string{"x"}) || v.TimeoutSeconds != 86400 || !v.UseLastCommit {
		t.Errorf("given %+v", v)
	}
}

// Acceptance: reserved_argument lists every offending name.
func TestValidateListsEveryReservedName(t *testing.T) {
	in, err := decodeInput(t, `{"repository_id": 1, "playbook": "p.yml", "server_ids": [1],
		"arguments": {"mangest_run_id": 1, "ok": 2, "ansible_become": true, "ansible_host": "x", "nested": {"ansible_user": "y"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = in.Validate()
	var reserved *ReservedError
	if !errors.As(err, &reserved) {
		t.Fatalf("Validate: %v, want a *ReservedError", err)
	}
	// Only top-level names are variables; a key inside a value is data.
	want := []string{"ansible_become", "ansible_host", "mangest_run_id"}
	if !slices.Equal(reserved.Names, want) {
		t.Errorf("names %q, want %q", reserved.Names, want)
	}
	for _, name := range want {
		if !strings.Contains(reserved.Message(), name) {
			t.Errorf("message %q does not name %s", reserved.Message(), name)
		}
	}
}

func TestValidateFieldErrors(t *testing.T) {
	base := `"repository_id": 1, "playbook": "p.yml", "server_ids": [1]`
	for _, tc := range []struct{ body, field string }{
		{`{"playbook": "p.yml", "server_ids": [1]}`, "repository_id"},
		{`{"repository_id": 0, "playbook": "p.yml", "server_ids": [1]}`, "repository_id"},
		{`{"repository_id": 1, "server_ids": [1]}`, "playbook"},
		{`{"repository_id": 1, "playbook": "", "server_ids": [1]}`, "playbook"},
		{`{"repository_id": 1, "playbook": "p.yml"}`, "server_ids"},
		{`{"repository_id": 1, "playbook": "p.yml", "server_ids": []}`, "server_ids"},
		{`{"repository_id": 1, "playbook": "p.yml", "server_ids": [1, 1]}`, "server_ids"},
		{`{"repository_id": 1, "playbook": "p.yml", "server_ids": [0]}`, "server_ids"},
		{`{` + base + `, "arguments": [1]}`, "arguments"},
		{`{` + base + `, "arguments": "x"}`, "arguments"},
		{`{` + base + `, "arguments": {"a": {"__ansible_unsafe": "x"}}}`, "arguments"},
		{`{` + base + `, "arguments": {"a": {"__ansible_vault": "x"}}}`, "arguments"},
		{`{` + base + `, "arguments": {"n": ` + strings.Repeat("9", 4301) + `}}`, "arguments"},
		{`{` + base + `, "arguments": {"deep": ` + strings.Repeat("[", 101) + strings.Repeat("]", 101) + `}}`, "arguments"},
		{`{` + base + `, "tags": ["has space"]}`, "tags"},
		{`{` + base + `, "skip_tags": [""]}`, "skip_tags"},
		{`{` + base + `, "timeout_seconds": 0}`, "timeout_seconds"},
		{`{` + base + `, "timeout_seconds": 86401}`, "timeout_seconds"},
		// An optional field may be left out, but null is not a value of
		// its type.
		{`{` + base + `, "arguments": null}`, "arguments"},
		{`{` + base + `, "arguments" : null }`, "arguments"},
		{`{` + base + `, "dry_run": null}`, "dry_run"},
		{`{` + base + `, "tags": null}`, "tags"},
		{`{` + base + `, "skip_tags": null}`, "skip_tags"},
		{`{` + base + `, "timeout_seconds": null}`, "timeout_seconds"},
		{`{` + base + `, "use_last_commit": null}`, "use_last_commit"},
		{`{"repository_id": null, "playbook": "p.yml", "server_ids": [1]}`, "repository_id"},
		{`{"repository_id": 1, "playbook": null, "server_ids": [1]}`, "playbook"},
		{`{"repository_id": 1, "playbook": "p.yml", "server_ids": null}`, "server_ids"},
	} {
		in, err := decodeInput(t, tc.body)
		if err != nil {
			t.Errorf("%s: decode: %v", tc.body[:min(len(tc.body), 80)], err)
			continue
		}
		_, err = in.Validate()
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: %v, want a field error for %s", tc.body[:min(len(tc.body), 80)], err, tc.field)
		}
	}
}

// Field names match exactly, and an unknown one is refused with the text
// encoding/json uses, which the API turns into validation_error.
func TestInputNamesMatchExactly(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"Playbook": "p.yml"}`, `json: unknown field "Playbook"`},
		{`{"server_id": [1]}`, `json: unknown field "server_id"`},
	} {
		if _, err := decodeInput(t, tc.body); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %s", tc.body, err, tc.want)
		}
	}
	for _, tc := range []struct{ body, field string }{
		{`{"repository_id": "1"}`, "repository_id"},
		{`{"server_ids": [1, "2"]}`, "server_ids.0"},
		{`{"server_ids": 1}`, "server_ids"},
		{`{"dry_run": "yes"}`, "dry_run"},
	} {
		_, err := decodeInput(t, tc.body)
		var typ *json.UnmarshalTypeError
		if !errors.As(err, &typ) || typ.Field != tc.field {
			t.Errorf("%s: %v, want a type error for %s", tc.body, err, tc.field)
		}
	}
	if _, err := decodeInput(t, `[1]`); err == nil {
		t.Error("a list was taken for the body")
	}
}
