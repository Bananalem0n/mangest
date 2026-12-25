package iam

import (
	"encoding/json"
	"unicode/utf8"
)

// The text editor sends the original document, not a JS reserialization
// that would silently remove duplicate keys. Only explicit policy:null disables.
func DecodeUpdate(raw []byte) (State, error) {
	var fields map[string]json.RawMessage
	var update State
	if !utf8.Valid(raw) || json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || hasDuplicate(raw) || string(fields["revision"]) == "null" || json.Unmarshal(fields["revision"], &update.Revision) != nil || update.Revision < 0 {
		return State{}, ErrInvalid
	}
	if doc, ok := fields["policy"]; ok {
		if string(doc) != "null" {
			update.Policy = doc
		}
	} else {
		var text string
		if json.Unmarshal(fields["policy_json"], &text) != nil || text == "" {
			return State{}, ErrInvalid
		}
		update.Policy = json.RawMessage(text)
	}
	return update, nil
}
