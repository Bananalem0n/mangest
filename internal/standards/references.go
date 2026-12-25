package standards

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mangest/internal/audit"
)

// Reference status values and byte caps from docs/api-slice-9.md.
const (
	ReferenceStatusUnverified = "unverified"
	ReferenceStatusReviewed   = "reviewed"

	maxRefSourceBytes     = 120
	maxRefEditionBytes    = 40
	maxRefProfileBytes    = 60
	maxRefIDBytes         = 40
	maxRefPlatformBytes   = 60
	maxRefLimitBytes      = 500
	maxRefReviewNoteBytes = 500
)

// ControlReference is one framework reference shown on a control.
type ControlReference struct {
	Source      string `json:"source"`
	Edition     string `json:"edition"`
	Profile     string `json:"profile"`
	Reference   string `json:"reference"`
	Status      string `json:"status"`
	Limitations string `json:"limitations"`
}

// StoredReference is the full framework reference returned by PUT control-references.
type StoredReference struct {
	Source      string     `json:"source"`
	Edition     string     `json:"edition"`
	Profile     string     `json:"profile"`
	Reference   string     `json:"reference"`
	Platform    string     `json:"platform"`
	Limitations string     `json:"limitations"`
	Status      string     `json:"status"`
	ReviewNote  string     `json:"review_note"`
	ReviewedBy  *PersonRef `json:"reviewed_by"`
	ReviewedAt  *time.Time `json:"reviewed_at"`
}

// ReferenceInput is one entry sent to SetReferences.
type ReferenceInput struct {
	Source      string `json:"source"`
	Edition     string `json:"edition"`
	Profile     string `json:"profile"`
	Reference   string `json:"reference"`
	Platform    string `json:"platform"`
	Limitations string `json:"limitations"`
	Status      string `json:"status"`
	ReviewNote  string `json:"review_note"`
}

// SetReferences replaces all framework references stored for controlID of
// taskID in project in one transaction.
func (s *Service) SetReferences(ctx context.Context, project, taskID int64, controlID string, refs []ReferenceInput) ([]StoredReference, error) {
	_, cat, err := s.taskCatalog(ctx, project, taskID)
	if err != nil {
		return nil, err
	}
	if cat == nil {
		return nil, ErrTaskHasNoCatalog
	}
	if !cat.Has(controlID) {
		return nil, ErrControlNotInCatalog
	}
	cleaned, err := cleanReferenceInputs(refs)
	if err != nil {
		return nil, err
	}

	now := s.now().UTC()
	nowStamp := now.Truncate(time.Second).Format(time.RFC3339)
	actor := audit.ActorOf(ctx)
	var actorID any
	if actor.UserID != 0 {
		actorID = actor.UserID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin set references: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var oldCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM control_references
		WHERE project_id = ? AND task_id = ? AND control_id = ?`, project, taskID, controlID).Scan(&oldCount); err != nil {
		return nil, fmt.Errorf("count old references: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM control_references
		WHERE project_id = ? AND task_id = ? AND control_id = ?`, project, taskID, controlID); err != nil {
		return nil, fmt.Errorf("clear old references: %w", err)
	}

	for _, r := range cleaned {
		var revBy, revAt any
		if r.Status == ReferenceStatusReviewed {
			revBy = actorID
			revAt = nowStamp
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO control_references
			(project_id, task_id, control_id, source, edition, profile, reference, platform, limitations, status, review_note, reviewed_by, reviewed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			project, taskID, controlID, r.Source, r.Edition, r.Profile, r.Reference, r.Platform, r.Limitations, r.Status, r.ReviewNote, revBy, revAt); err != nil {
			return nil, fmt.Errorf("insert control reference: %w", err)
		}
	}

	if err := audit.Record(ctx, tx, audit.Event{
		ProjectID:   project,
		Action:      "control_reference.updated",
		SubjectType: "task",
		SubjectID:   taskID,
		SubjectName: controlID,
		Changes: audit.Changes{
			"control_id": {nil, controlID},
			"count":      {oldCount, len(cleaned)},
		},
		At: now,
	}); err != nil {
		return nil, err
	}

	out, err := loadStoredReferences(ctx, tx, project, taskID, controlID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit set references: %w", err)
	}
	return out, nil
}

func (s *Service) referencesForPlatform(ctx context.Context, project, taskID int64, reportPlatform string) (map[string][]ControlReference, error) {
	rows, err := s.q.QueryContext(ctx, `SELECT control_id, source, edition, profile, reference, platform, status, limitations
		FROM control_references
		WHERE project_id = ? AND task_id = ?
		ORDER BY id ASC`, project, taskID)
	if err != nil {
		return nil, fmt.Errorf("read references for task %d: %w", taskID, err)
	}
	defer rows.Close()
	out := map[string][]ControlReference{}
	for rows.Next() {
		var (
			controlID, plat string
			ref             ControlReference
		)
		if err := rows.Scan(&controlID, &ref.Source, &ref.Edition, &ref.Profile, &ref.Reference, &plat, &ref.Status, &ref.Limitations); err != nil {
			return nil, fmt.Errorf("scan reference for task %d: %w", taskID, err)
		}
		if plat != "" && (reportPlatform == "" || plat != reportPlatform) {
			continue
		}
		out[controlID] = append(out[controlID], ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read references for task %d: %w", taskID, err)
	}
	return out, nil
}

func loadStoredReferences(ctx context.Context, q querier, project, taskID int64, controlID string) ([]StoredReference, error) {
	rows, err := q.QueryContext(ctx, `SELECT cr.source, cr.edition, cr.profile, cr.reference, cr.platform,
		cr.limitations, cr.status, cr.review_note, cr.reviewed_by, COALESCE(u.display_name, ''), cr.reviewed_at
		FROM control_references cr
		LEFT JOIN users u ON u.id = cr.reviewed_by
		WHERE cr.project_id = ? AND cr.task_id = ? AND cr.control_id = ?
		ORDER BY cr.id ASC`, project, taskID, controlID)
	if err != nil {
		return nil, fmt.Errorf("read stored references for task %d control %s: %w", taskID, controlID, err)
	}
	defer rows.Close()
	out := []StoredReference{}
	for rows.Next() {
		var (
			ref           StoredReference
			reviewedByID  sql.NullInt64
			reviewedByNam string
			reviewedAtStr sql.NullString
		)
		if err := rows.Scan(&ref.Source, &ref.Edition, &ref.Profile, &ref.Reference, &ref.Platform,
			&ref.Limitations, &ref.Status, &ref.ReviewNote, &reviewedByID, &reviewedByNam, &reviewedAtStr); err != nil {
			return nil, fmt.Errorf("scan stored reference: %w", err)
		}
		if reviewedByID.Valid && reviewedAtStr.Valid {
			at, err := time.Parse(time.RFC3339, reviewedAtStr.String)
			if err != nil {
				return nil, fmt.Errorf("parse reviewed_at: %w", err)
			}
			atUTC := at.UTC()
			ref.ReviewedAt = &atUTC
			ref.ReviewedBy = &PersonRef{ID: reviewedByID.Int64, Name: reviewedByNam}
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read stored references for task %d control %s: %w", taskID, controlID, err)
	}
	return out, nil
}

func cleanReferenceInputs(refs []ReferenceInput) ([]ReferenceInput, error) {
	type refKey struct{ source, edition, profile string }
	seen := make(map[refKey]struct{}, len(refs))
	out := make([]ReferenceInput, len(refs))
	for i, r := range refs {
		src, err := cleanRefText(fmt.Sprintf("references.%d.source", i), r.Source, 1, maxRefSourceBytes)
		if err != nil {
			return nil, err
		}
		ed, err := cleanRefText(fmt.Sprintf("references.%d.edition", i), r.Edition, 1, maxRefEditionBytes)
		if err != nil {
			return nil, err
		}
		prof, err := cleanRefText(fmt.Sprintf("references.%d.profile", i), r.Profile, 1, maxRefProfileBytes)
		if err != nil {
			return nil, err
		}
		refID, err := cleanRefText(fmt.Sprintf("references.%d.reference", i), r.Reference, 1, maxRefIDBytes)
		if err != nil {
			return nil, err
		}
		plat, err := cleanRefText(fmt.Sprintf("references.%d.platform", i), r.Platform, 0, maxRefPlatformBytes)
		if err != nil {
			return nil, err
		}
		lim, err := cleanRefText(fmt.Sprintf("references.%d.limitations", i), r.Limitations, 0, maxRefLimitBytes)
		if err != nil {
			return nil, err
		}
		status := strings.TrimSpace(r.Status)
		if status == "" {
			status = ReferenceStatusUnverified
		}
		if status != ReferenceStatusUnverified && status != ReferenceStatusReviewed {
			return nil, &FieldError{
				Field:   fmt.Sprintf("references.%d.status", i),
				Message: "status must be unverified or reviewed.",
			}
		}
		note, err := cleanRefText(fmt.Sprintf("references.%d.review_note", i), r.ReviewNote, 0, maxRefReviewNoteBytes)
		if err != nil {
			return nil, err
		}
		if status == ReferenceStatusReviewed && note == "" {
			return nil, &FieldError{
				Field:   fmt.Sprintf("references.%d.review_note", i),
				Message: "review_note is required when status is reviewed.",
			}
		}
		k := refKey{src, ed, prof}
		if _, dup := seen[k]; dup {
			return nil, &FieldError{
				Field:   "references",
				Message: "Each reference must have a unique source, edition and profile.",
			}
		}
		seen[k] = struct{}{}
		out[i] = ReferenceInput{
			Source:      src,
			Edition:     ed,
			Profile:     prof,
			Reference:   refID,
			Platform:    plat,
			Limitations: lim,
			Status:      status,
			ReviewNote:  note,
		}
	}
	return out, nil
}

func cleanRefText(field, raw string, minBytes, maxBytes int) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &FieldError{Field: field, Message: "must be valid UTF-8 text."}
	}
	for _, r := range raw {
		if unicode.IsControl(r) && r != '\n' {
			return "", &FieldError{Field: field, Message: "may not contain control characters."}
		}
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < minBytes || len(trimmed) > maxBytes {
		if minBytes > 0 {
			return "", &FieldError{Field: field, Message: fmt.Sprintf("must be %d to %d bytes.", minBytes, maxBytes)}
		}
		return "", &FieldError{Field: field, Message: fmt.Sprintf("may be at most %d bytes.", maxBytes)}
	}
	return trimmed, nil
}
