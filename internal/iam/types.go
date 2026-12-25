package iam

import "encoding/json"

type State struct {
	Revision int64           `json:"revision"`
	Policy   json.RawMessage `json:"policy"`
}
