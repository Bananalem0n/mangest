package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// Evidence catalog limits and format identifier from docs/api-slice-9.md,
// "Declaring a check's controls".
const (
	// EvidenceFormat identifies the version 1 control evidence schema.
	EvidenceFormat = "mangest.control-evidence/1"
	// MaxCatalogControls is the most controls one task catalog may list.
	MaxCatalogControls = 5000
	// MaxControlTitle is the byte limit of a trimmed control title.
	MaxControlTitle = 120
)

// CatalogControl is one check item a task's evidence catalog declares.
type CatalogControl struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Catalog lists the controls a check task reports structured findings for.
// It is part of the task's versioned definition.
type Catalog struct {
	Format   string           `json:"format"`
	Check    string           `json:"check"`
	Revision int              `json:"revision"`
	Controls []CatalogControl `json:"controls"`

	byID map[string]struct{}
}

// IsControlID reports whether s matches the contract's check and control id
// pattern.
func IsControlID(s string) bool {
	return slugPattern.MatchString(s)
}

func (c *Catalog) buildIndex() {
	m := make(map[string]struct{}, len(c.Controls))
	for _, ctrl := range c.Controls {
		m[ctrl.ID] = struct{}{}
	}
	c.byID = m
}

// Has reports whether id is a control in the catalog.
func (c *Catalog) Has(id string) bool {
	if c == nil {
		return false
	}
	if c.byID == nil && len(c.Controls) > 0 {
		c.buildIndex()
	}
	_, ok := c.byID[id]
	return ok
}

// UnmarshalJSON decodes a catalog and builds its control lookup index.
func (c *Catalog) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*c = Catalog{}
		return nil
	}
	type rawCatalog struct {
		Format   string           `json:"format"`
		Check    string           `json:"check"`
		Revision int              `json:"revision"`
		Controls []CatalogControl `json:"controls"`
	}
	var raw rawCatalog
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = Catalog{
		Format:   raw.Format,
		Check:    raw.Check,
		Revision: raw.Revision,
		Controls: raw.Controls,
	}
	c.buildIndex()
	return nil
}

// Validate checks c against the contract's catalog rules and returns a
// cleaned copy with trimmed titles and a populated lookup index.
func (c *Catalog) Validate() (*Catalog, *FieldError) {
	if c == nil {
		return nil, nil
	}
	if c.Format != EvidenceFormat {
		return nil, fieldError("evidence.format", "format must be %s.", EvidenceFormat)
	}
	if !IsControlID(c.Check) {
		return nil, fieldError("evidence.check", "check must be 1 to 63 lowercase letters, digits and hyphens, starting with a letter or digit.")
	}
	if c.Revision < 1 {
		return nil, fieldError("evidence.revision", "revision must be a whole number of 1 or higher.")
	}
	if len(c.Controls) < 1 || len(c.Controls) > MaxCatalogControls {
		return nil, fieldError("evidence.controls", "controls must list from 1 to %d controls.", MaxCatalogControls)
	}
	byID := make(map[string]struct{}, len(c.Controls))
	controls := make([]CatalogControl, len(c.Controls))
	for i, ctrl := range c.Controls {
		idField := fmt.Sprintf("evidence.controls.%d.id", i)
		if !IsControlID(ctrl.ID) {
			return nil, fieldError(idField, "id must be 1 to 63 lowercase letters, digits and hyphens, starting with a letter or digit.")
		}
		if _, dup := byID[ctrl.ID]; dup {
			return nil, fieldError(idField, "The catalog already has a control with id %s. Give each control a different id.", ctrl.ID)
		}
		titleField := fmt.Sprintf("evidence.controls.%d.title", i)
		title, ferr := cleanControlTitle(titleField, ctrl.Title)
		if ferr != nil {
			return nil, ferr
		}
		byID[ctrl.ID] = struct{}{}
		controls[i] = CatalogControl{ID: ctrl.ID, Title: title}
	}
	return &Catalog{
		Format:   c.Format,
		Check:    c.Check,
		Revision: c.Revision,
		Controls: controls,
		byID:     byID,
	}, nil
}

func cleanControlTitle(field, text string) (string, *FieldError) {
	if !utf8.ValidString(text) {
		return "", fieldError(field, "title must be valid UTF-8 text.")
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return "", fieldError(field, "title must be one line of plain text with no control characters.")
		}
	}
	text = strings.TrimSpace(text)
	if len(text) == 0 {
		return "", fieldError(field, "title is required.")
	}
	if len(text) > MaxControlTitle {
		return "", fieldError(field, "title may be at most %d bytes.", MaxControlTitle)
	}
	return text, nil
}

func evidenceOf(v *yaml.Node) (*Catalog, error) {
	if v.Kind != yaml.MappingNode {
		return nil, fileError(v.Line, "evidence must be a mapping with format, check, revision and controls.")
	}
	var cat Catalog
	seen := map[string]bool{}
	for i := 0; i < len(v.Content); i += 2 {
		k, val := v.Content[i], v.Content[i+1]
		key, err := keyOf(k, seen)
		if err != nil {
			return nil, err
		}
		switch key {
		case "format":
			cat.Format, err = stringOf(key, val)
		case "check":
			cat.Check, err = stringOf(key, val)
		case "revision":
			cat.Revision, err = intOf(key, val)
		case "controls":
			cat.Controls, err = controlsOf(val)
		default:
			return nil, fileError(k.Line, "unknown key %q in evidence. evidence may have format, check, revision and controls.", key)
		}
		if err != nil {
			return nil, err
		}
	}
	for _, need := range []string{"format", "check", "revision", "controls"} {
		if !seen[need] {
			return nil, fileError(v.Line, "evidence has no %s. evidence needs format, check, revision and controls.", need)
		}
	}
	return &cat, nil
}

func controlsOf(v *yaml.Node) ([]CatalogControl, error) {
	if v.Kind != yaml.SequenceNode {
		return nil, fileError(v.Line, "controls must be a list.")
	}
	out := make([]CatalogControl, 0, len(v.Content))
	for _, item := range v.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fileError(item.Line, "each entry of controls must be a mapping with id and title.")
		}
		var ctrl CatalogControl
		seen := map[string]bool{}
		for i := 0; i < len(item.Content); i += 2 {
			k, val := item.Content[i], item.Content[i+1]
			key, err := keyOf(k, seen)
			if err != nil {
				return nil, err
			}
			switch key {
			case "id":
				ctrl.ID, err = stringOf(key, val)
			case "title":
				ctrl.Title, err = stringOf(key, val)
			default:
				return nil, fileError(k.Line, "unknown key %q in a control. A control may have id and title.", key)
			}
			if err != nil {
				return nil, err
			}
		}
		for _, need := range []string{"id", "title"} {
			if !seen[need] {
				return nil, fileError(item.Line, "a control has no %s. Each control needs id and title.", need)
			}
		}
		out = append(out, ctrl)
	}
	return out, nil
}

type fileControl struct {
	ID    string `yaml:"id"`
	Title string `yaml:"title"`
}

type fileEvidence struct {
	Format   string        `yaml:"format"`
	Check    string        `yaml:"check"`
	Revision int           `yaml:"revision"`
	Controls []fileControl `yaml:"controls"`
}

func toFileEvidence(c *Catalog) *fileEvidence {
	if c == nil {
		return nil
	}
	fe := &fileEvidence{
		Format:   c.Format,
		Check:    c.Check,
		Revision: c.Revision,
		Controls: make([]fileControl, len(c.Controls)),
	}
	for i, ctrl := range c.Controls {
		fe.Controls[i] = fileControl{ID: ctrl.ID, Title: ctrl.Title}
	}
	return fe
}
