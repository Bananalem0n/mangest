package runs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"mangest/internal/tasks"
)

// Size limits for --evidence-max-kib and findings ingestion (docs/api-slice-9.md,
// "Start-up option").
const (
	// DefaultEvidenceMaxKiB is the default findings file size cap in KiB.
	DefaultEvidenceMaxKiB = 1024
	// MinEvidenceMaxKiB is the smallest allowed --evidence-max-kib in KiB.
	MinEvidenceMaxKiB = 64
	// MaxEvidenceMaxKiB is the largest allowed --evidence-max-kib in KiB.
	MaxEvidenceMaxKiB = 8192

	// DefaultEvidenceMaxBytes is DefaultEvidenceMaxKiB in bytes.
	DefaultEvidenceMaxBytes = int64(DefaultEvidenceMaxKiB) << 10
	// MinEvidenceMaxBytes is MinEvidenceMaxKiB in bytes.
	MinEvidenceMaxBytes = int64(MinEvidenceMaxKiB) << 10
	// MaxEvidenceMaxBytes is MaxEvidenceMaxKiB in bytes.
	MaxEvidenceMaxBytes = int64(MaxEvidenceMaxKiB) << 10

	// EvidenceArtifactsDir is the subfolder under a run's artifacts folder
	// where check playbooks write per-server findings files.
	EvidenceArtifactsDir = "mangest-evidence"
)

// Field byte caps inside a findings file (docs/api-slice-9.md, "Writing
// findings").
const (
	// MaxObservedBytes is the byte cap on a control's observed text.
	MaxObservedBytes = 300
	// MaxExpectedBytes is the byte cap on a control's expected text.
	MaxExpectedBytes = 200
	// MaxPlatformFieldBytes is the byte cap on platform.distribution and
	// platform.version.
	MaxPlatformFieldBytes = 100
	// MaxPlatformJSONBytes is the byte cap on the stored compact platform JSON.
	MaxPlatformJSONBytes = 300
	// MaxDetailBytes is the byte cap on evidence_reports.detail.
	MaxDetailBytes = 300
)

// Report statuses stored in evidence_reports.status.
const (
	// ReportStatusAccepted means the findings file passed every check and its
	// control observations were stored.
	ReportStatusAccepted = "accepted"
	// ReportStatusMissing means no findings file existed for a targeted server.
	ReportStatusMissing = "missing"
	// ReportStatusRejected means the run did not complete or the findings file
	// broke a validation or secret rule.
	ReportStatusRejected = "rejected"
)

// Report rejection reasons stored in evidence_reports.reason.
const (
	// ReasonRunIncomplete means the run was cancelled, timed out, interrupted
	// by a restart or ended with ansible_error.
	ReasonRunIncomplete = "run_incomplete"
	// ReasonNotAFile means the path or parent was a link, pipe, folder or
	// unsafe name rather than a regular file.
	ReasonNotAFile = "not_a_file"
	// ReasonTooLarge means the findings file exceeded --evidence-max-kib.
	ReasonTooLarge = "too_large"
	// ReasonNotValidJSON means the file was not one valid UTF-8 JSON object
	// matching the findings envelope.
	ReasonNotValidJSON = "not_valid_json"
	// ReasonDoesNotMatchTask means format, check or revision differed from the
	// task version's catalog.
	ReasonDoesNotMatchTask = "does_not_match_task"
	// ReasonWrongServer means host did not equal the server's name in the run.
	ReasonWrongServer = "wrong_server"
	// ReasonControlInvalid means a reported control failed catalog, duplicate,
	// outcome, length or character rules.
	ReasonControlInvalid = "control_invalid"
	// ReasonContainsSecret means a text field matched the run's secret hide
	// list or a private key marker.
	ReasonContainsSecret = "contains_secret"
)

// Control outcomes stored in control_observations.outcome.
const (
	// OutcomeMet means the server met what the control checked.
	OutcomeMet = "met"
	// OutcomeNotMet means the server differed from what the control checked.
	OutcomeNotMet = "not_met"
	// OutcomeNotApplicable means the control did not apply to this server.
	OutcomeNotApplicable = "not_applicable"
	// OutcomeUnknown means the check could not tell whether the control was met.
	OutcomeUnknown = "unknown"
	// OutcomeCheckFailed means the check command itself failed on this control.
	OutcomeCheckFailed = "check_failed"
)

// ParsedControl is one validated control observation from a findings file.
type ParsedControl struct {
	ID       string
	Outcome  string
	Observed string
	Expected string
}

// ParsedFindings holds the validated contents of one server's findings file.
type ParsedFindings struct {
	Check                string
	Revision             int
	Host                 string
	PlatformDistribution string
	PlatformVersion      string
	PlatformJSON         string
	Controls             []ParsedControl
}

type rawPlatform struct {
	Distribution string `json:"distribution"`
	Version      string `json:"version"`
}

type rawControl struct {
	ID       *string `json:"id"`
	Outcome  *string `json:"outcome"`
	Observed *string `json:"observed"`
	Expected *string `json:"expected"`
}

type rawFindings struct {
	Format   string        `json:"format"`
	Check    string        `json:"check"`
	Revision int           `json:"revision"`
	Host     string        `json:"host"`
	Platform *rawPlatform  `json:"platform"`
	Controls *[]rawControl `json:"controls"`
}

// JudgeFindings validates one findings file's bytes against cat and serverName
// without touching the file system or database. On success reason is "". On
// refusal it returns the contract's reason code and a safe detail string.
func JudgeFindings(raw []byte, cat *tasks.Catalog, serverName string) (ParsedFindings, string, string) {
	if cat == nil {
		return ParsedFindings{}, ReasonDoesNotMatchTask, ""
	}
	if !utf8.Valid(raw) {
		return ParsedFindings{}, ReasonNotValidJSON, ""
	}
	if err := checkSingleJSONObject(raw); err != nil {
		return ParsedFindings{}, ReasonNotValidJSON, ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc rawFindings
	if err := dec.Decode(&doc); err != nil {
		return ParsedFindings{}, ReasonNotValidJSON, ""
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return ParsedFindings{}, ReasonNotValidJSON, ""
	}
	if doc.Controls == nil {
		return ParsedFindings{}, ReasonNotValidJSON, ""
	}

	platformJSON := "{}"
	var dist, ver string
	if doc.Platform != nil {
		dist, ver = doc.Platform.Distribution, doc.Platform.Version
		if !validPlainText(dist, MaxPlatformFieldBytes) || !validPlainText(ver, MaxPlatformFieldBytes) {
			return ParsedFindings{}, ReasonNotValidJSON, ""
		}
		encoded, ok := encodePlatform(dist, ver)
		if !ok {
			return ParsedFindings{}, ReasonNotValidJSON, ""
		}
		platformJSON = encoded
	}

	if doc.Format != tasks.EvidenceFormat || doc.Check != cat.Check || doc.Revision != cat.Revision {
		return ParsedFindings{}, ReasonDoesNotMatchTask, ""
	}
	if doc.Host != serverName {
		return ParsedFindings{}, ReasonWrongServer, ""
	}

	seen := make(map[string]struct{}, len(*doc.Controls))
	controls := make([]ParsedControl, 0, len(*doc.Controls))
	for _, ctrl := range *doc.Controls {
		if ctrl.ID == nil || ctrl.Outcome == nil || ctrl.Observed == nil || ctrl.Expected == nil {
			return ParsedFindings{}, ReasonControlInvalid, "control has a missing or null field"
		}
		id, outcome, observed, expected := *ctrl.ID, *ctrl.Outcome, *ctrl.Observed, *ctrl.Expected
		if !cat.Has(id) {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail("unknown", "id is not in the catalog")
		}
		if _, dup := seen[id]; dup {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail(id, "duplicate control id")
		}
		if !validOutcome(outcome) {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail(id, "invalid outcome")
		}
		if !utf8.ValidString(observed) || hasControlRune(observed) {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail(id, "observed contains control characters")
		}
		if len(observed) > MaxObservedBytes {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail(id, "observed exceeds 300 bytes")
		}
		if !utf8.ValidString(expected) || hasControlRune(expected) {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail(id, "expected contains control characters")
		}
		if len(expected) > MaxExpectedBytes {
			return ParsedFindings{}, ReasonControlInvalid, controlDetail(id, "expected exceeds 200 bytes")
		}
		seen[id] = struct{}{}
		controls = append(controls, ParsedControl{ID: id, Outcome: outcome, Observed: observed, Expected: expected})
	}

	return ParsedFindings{
		Check:                doc.Check,
		Revision:             doc.Revision,
		Host:                 doc.Host,
		PlatformDistribution: dist,
		PlatformVersion:      ver,
		PlatformJSON:         platformJSON,
		Controls:             controls,
	}, "", ""
}

func checkSingleJSONObject(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	first, err := dec.Token()
	if err != nil {
		return err
	}
	if first != json.Delim('{') {
		return errors.New("findings root is not an object")
	}
	if err := walkObjectTokens(dec, 1); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after findings object")
	}
	return nil
}

// maxFindingsDepth bounds nesting. A findings file is four levels deep; the
// walk is recursive, and a file of nothing but brackets must not be able to
// grow the stack without limit.
const maxFindingsDepth = 16

func walkObjectTokens(dec *json.Decoder, depth int) error {
	if depth > maxFindingsDepth {
		return errors.New("findings nested too deep")
	}
	seen := map[string]struct{}{}
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if tok == json.Delim('}') {
			return nil
		}
		key, ok := tok.(string)
		if !ok || key != strings.ToLower(key) {
			return errors.New("invalid or non-lowercase object key")
		}
		if _, dup := seen[key]; dup {
			return errors.New("duplicate object key")
		}
		seen[key] = struct{}{}
		val, err := dec.Token()
		if err != nil {
			return err
		}
		if err := walkValueTokens(dec, val, depth); err != nil {
			return err
		}
	}
}

func walkValueTokens(dec *json.Decoder, tok json.Token, depth int) error {
	if depth > maxFindingsDepth {
		return errors.New("findings nested too deep")
	}
	if tok == nil {
		return errors.New("null value is not allowed")
	}
	switch tok {
	case json.Delim('{'):
		return walkObjectTokens(dec, depth+1)
	case json.Delim('['):
		for {
			elem, err := dec.Token()
			if err != nil {
				return err
			}
			if elem == json.Delim(']') {
				return nil
			}
			if err := walkValueTokens(dec, elem, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
}

func validOutcome(s string) bool {
	switch s {
	case OutcomeMet, OutcomeNotMet, OutcomeNotApplicable, OutcomeUnknown, OutcomeCheckFailed:
		return true
	default:
		return false
	}
}

func validPlainText(s string, maxBytes int) bool {
	return len(s) <= maxBytes && utf8.ValidString(s) && !hasControlRune(s)
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func encodePlatform(dist, ver string) (string, bool) {
	if dist == "" && ver == "" {
		return "{}", true
	}
	type compactPlatform struct {
		Distribution string `json:"distribution,omitempty"`
		Version      string `json:"version,omitempty"`
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(compactPlatform{Distribution: dist, Version: ver}); err != nil {
		return "", false
	}
	s := strings.TrimSuffix(buf.String(), "\n")
	if len(s) > MaxPlatformJSONBytes {
		return "", false
	}
	return s, true
}

// controlDetail names the offending control id and the rule that failed without
// echoing untrusted text. An id that does not match the catalog id syntax is
// replaced by a placeholder so arbitrary text cannot enter detail.
func controlDetail(id, rule string) string {
	label := id
	if !tasks.IsControlID(label) {
		label = "unknown"
	}
	return clipUTF8(fmt.Sprintf("%s: %s", label, rule), MaxDetailBytes)
}

func clipUTF8(s string, maxBytes int) string {
	for len(s) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		if size <= 0 {
			return s[:maxBytes]
		}
		s = s[:len(s)-size]
	}
	return s
}

func hasHiddenFindings(h *valueHider, pf ParsedFindings) bool {
	if hasHiddenText(h, pf.Host) || hasHiddenText(h, pf.PlatformDistribution) || hasHiddenText(h, pf.PlatformVersion) {
		return true
	}
	for _, ctrl := range pf.Controls {
		if hasHiddenText(h, ctrl.Observed) || hasHiddenText(h, ctrl.Expected) {
			return true
		}
	}
	return false
}

func hasHiddenText(h *valueHider, s string) bool {
	if s == "" {
		return false
	}
	if h != nil && h.hide(s) != s {
		return true
	}
	if keyEnd.MatchString(s) {
		return true
	}
	var kh keyHider
	var out []byte
	out = append(out, kh.write([]byte(s))...)
	out = append(out, kh.flush()...)
	return string(out) != s
}
