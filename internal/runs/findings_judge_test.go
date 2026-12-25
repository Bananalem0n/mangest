package runs

import (
	"fmt"
	"strings"
	"testing"

	"mangest/internal/tasks"
)

func judgeCatalog() *tasks.Catalog {
	cat, err := (&tasks.Catalog{
		Format:   tasks.EvidenceFormat,
		Check:    "check",
		Revision: 1,
		Controls: []tasks.CatalogControl{
			{ID: "one", Title: "One"},
			{ID: "two", Title: "Two"},
		},
	}).Validate()
	if err != nil {
		panic(err)
	}
	return cat
}

func validFindings() string {
	return `{"format":"mangest.control-evidence/1","check":"check","revision":1,"host":"host","platform":{"distribution":"Debian","version":"12"},"controls":[{"id":"one","outcome":"met","observed":"yes","expected":"yes"}]}`
}

func TestJudgeFindingsRules(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		reason string
		bad    string
	}{
		{"valid partial catalog", validFindings(), "", ""},
		{"empty", "", ReasonNotValidJSON, ""},
		{"invalid utf8", string([]byte{0xff}), ReasonNotValidJSON, ""},
		{"two values", validFindings() + validFindings(), ReasonNotValidJSON, ""},
		{"trailing text", validFindings() + "trailing_bad_text", ReasonNotValidJSON, "trailing_bad_text"},
		{"array", "[]", ReasonNotValidJSON, ""},
		{"unknown top", strings.Replace(validFindings(), `"format"`, `"extra_bad_top":"x","format"`, 1), ReasonNotValidJSON, "extra_bad_top"},
		{"unknown platform", strings.Replace(validFindings(), `"distribution"`, `"extra_bad_plat":"x","distribution"`, 1), ReasonNotValidJSON, "extra_bad_plat"},
		{"unknown control", strings.Replace(validFindings(), `"outcome"`, `"extra_bad_ctrl":"x","outcome"`, 1), ReasonNotValidJSON, "extra_bad_ctrl"},
		{"duplicate top", strings.Replace(validFindings(), `"format":`, `"format":"dup_bad_top","format":`, 1), ReasonNotValidJSON, "dup_bad_top"},
		{"duplicate control key", strings.Replace(validFindings(), `"outcome":`, `"outcome":"dup_bad_ctrl","outcome":`, 1), ReasonNotValidJSON, "dup_bad_ctrl"},
		{"wrong format", strings.Replace(validFindings(), tasks.EvidenceFormat, "wrong_bad_fmt", 1), ReasonDoesNotMatchTask, "wrong_bad_fmt"},
		{"wrong check", strings.Replace(validFindings(), `"check":"check"`, `"check":"other_bad_chk"`, 1), ReasonDoesNotMatchTask, "other_bad_chk"},
		{"wrong revision", strings.Replace(validFindings(), `"revision":1`, `"revision":2`, 1), ReasonDoesNotMatchTask, ""},
		{"revision float", strings.Replace(validFindings(), `"revision":1`, `"revision":1.0`, 1), ReasonNotValidJSON, ""},
		{"revision string", strings.Replace(validFindings(), `"revision":1`, `"revision":"1"`, 1), ReasonNotValidJSON, ""},
		{"revision negative", strings.Replace(validFindings(), `"revision":1`, `"revision":-1`, 1), ReasonDoesNotMatchTask, ""},
		{"revision overflow", strings.Replace(validFindings(), `"revision":1`, `"revision":1e999`, 1), ReasonNotValidJSON, ""},
		{"wrong host", strings.Replace(validFindings(), `"host":"host"`, `"host":"other_bad_host"`, 1), ReasonWrongServer, "other_bad_host"},
		{"unknown control id", strings.Replace(validFindings(), `"id":"one"`, `"id":"missing"`, 1), ReasonControlInvalid, "missing"},
		{"repeated id", strings.Replace(validFindings(), `]}`, `,{"id":"one","outcome":"met","observed":"","expected":""}]}`, 1), ReasonControlInvalid, ""},
		{"accepted outcome", strings.Replace(validFindings(), `"met"`, `"accepted"`, 1), ReasonControlInvalid, "accepted"},
		{"accepted exception", strings.Replace(validFindings(), `"met"`, `"accepted_exception"`, 1), ReasonControlInvalid, "accepted_exception"},
		{"observed too long", strings.Replace(validFindings(), `"observed":"yes"`, fmt.Sprintf(`"observed":%q`, "badobs_"+strings.Repeat("x", MaxObservedBytes)), 1), ReasonControlInvalid, "badobs_"},
		{"expected too long", strings.Replace(validFindings(), `"expected":"yes"`, fmt.Sprintf(`"expected":%q`, "badexp_"+strings.Repeat("x", MaxExpectedBytes)), 1), ReasonControlInvalid, "badexp_"},
		{"control char in observed", strings.Replace(validFindings(), `"observed":"yes"`, `"observed":"bad_obs\u0001"`, 1), ReasonControlInvalid, "bad_obs"},
		{"control char in expected", strings.Replace(validFindings(), `"expected":"yes"`, `"expected":"bad_exp\u0001"`, 1), ReasonControlInvalid, "bad_exp"},
		{"control char in platform", strings.Replace(validFindings(), `"Debian"`, `"bad_plat\u0001"`, 1), ReasonNotValidJSON, "bad_plat"},
		{"newline in observed", strings.Replace(validFindings(), `"observed":"yes"`, `"observed":"bad_nl\nline"`, 1), ReasonControlInvalid, "bad_nl"},
		{"newline in expected", strings.Replace(validFindings(), `"expected":"yes"`, `"expected":"bad_nl\nline"`, 1), ReasonControlInvalid, "bad_nl"},
		{"newline in platform", strings.Replace(validFindings(), `"12"`, `"bad_nl\n12"`, 1), ReasonNotValidJSON, "bad_nl"},
		{"missing controls", strings.Replace(validFindings(), `,"controls":[{"id":"one","outcome":"met","observed":"yes","expected":"yes"}]`, "", 1), ReasonNotValidJSON, ""},
		{"empty controls", strings.Replace(validFindings(), `[{"id":"one","outcome":"met","observed":"yes","expected":"yes"}]`, "[]", 1), "", ""},
		{"null observed", strings.Replace(validFindings(), `"observed":"yes"`, `"observed":null`, 1), ReasonNotValidJSON, ""},
		{"null format", strings.Replace(validFindings(), `"format":"`+tasks.EvidenceFormat+`"`, `"format":null`, 1), ReasonNotValidJSON, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason, detail := JudgeFindings([]byte(tc.raw), judgeCatalog(), "host")
			if reason != tc.reason {
				t.Fatalf("reason %q, want %q (detail=%q, result=%+v)", reason, tc.reason, detail, got)
			}
			if tc.name == "valid partial catalog" && len(got.Controls) != 1 {
				t.Fatalf("got %d controls, want 1 (unreported control stays absent at read time)", len(got.Controls))
			}
			if tc.bad != "" && strings.Contains(detail, tc.bad) {
				t.Errorf("detail echoed bad value %q: %q", tc.bad, detail)
			}
		})
	}
}

func TestJudgeFindingsByteCapsAndDeepInput(t *testing.T) {
	// Observed cap: 300 bytes exact, 301 rejected; 3-byte UTF-8 rune ("€")
	// crossing the 300-byte boundary proves counting is in bytes, not runes.
	for _, tc := range []struct {
		name   string
		val    string
		reason string
	}{
		{"observed 300 ascii", strings.Repeat("x", MaxObservedBytes), ""},
		{"observed 301 ascii", strings.Repeat("x", MaxObservedBytes+1), ReasonControlInvalid},
		{"observed 300 utf8", strings.Repeat("x", MaxObservedBytes-3) + "€", ""},
		{"observed 301 utf8", strings.Repeat("x", MaxObservedBytes-2) + "€", ReasonControlInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(validFindings(), `"observed":"yes"`, fmt.Sprintf(`"observed":%q`, tc.val), 1)
			_, reason, _ := JudgeFindings([]byte(raw), judgeCatalog(), "host")
			if reason != tc.reason {
				t.Fatalf("%s (bytes=%d): got reason %q, want %q", tc.name, len(tc.val), reason, tc.reason)
			}
		})
	}

	// Expected cap: 200 bytes exact, 201 rejected; 3-byte UTF-8 rune crossing.
	for _, tc := range []struct {
		name   string
		val    string
		reason string
	}{
		{"expected 200 ascii", strings.Repeat("x", MaxExpectedBytes), ""},
		{"expected 201 ascii", strings.Repeat("x", MaxExpectedBytes+1), ReasonControlInvalid},
		{"expected 200 utf8", strings.Repeat("x", MaxExpectedBytes-3) + "€", ""},
		{"expected 201 utf8", strings.Repeat("x", MaxExpectedBytes-2) + "€", ReasonControlInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(validFindings(), `"expected":"yes"`, fmt.Sprintf(`"expected":%q`, tc.val), 1)
			_, reason, _ := JudgeFindings([]byte(raw), judgeCatalog(), "host")
			if reason != tc.reason {
				t.Fatalf("%s (bytes=%d): got reason %q, want %q", tc.name, len(tc.val), reason, tc.reason)
			}
		})
	}

	deep := "{}"
	for range 10000 {
		deep = `{"x":` + deep + "}"
	}
	_, reason, _ := JudgeFindings([]byte(deep), judgeCatalog(), "host")
	if reason != ReasonNotValidJSON {
		t.Fatalf("deep input reason %q, want %q", reason, ReasonNotValidJSON)
	}
}
