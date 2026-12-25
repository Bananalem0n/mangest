package iam

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

func Parse(raw []byte, project int64) (*Policy, error) {
	if len(raw) == 0 || len(raw) > 32*1024 || !utf8.Valid(raw) || project <= 0 {
		return nil, ErrInvalid
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, ErrInvalid
	}
	if d.Decode(&struct{}{}) != io.EOF || hasDuplicate(raw) {
		return nil, ErrInvalid
	}
	o, ok := v.(map[string]any)
	if !ok || len(o) != 2 || o["Version"] != "1" {
		return nil, ErrInvalid
	}
	arr, ok := o["Statement"].([]any)
	if !ok || len(arr) > 100 {
		return nil, ErrInvalid
	}
	p := &Policy{}
	for _, x := range arr {
		s, ok := parseStatement(x, project)
		if !ok {
			return nil, ErrInvalid
		}
		p.statements = append(p.statements, s)
	}
	return p, nil
}

func parseStatement(x any, project int64) (statement, bool) {
	o, ok := x.(map[string]any)
	if !ok || len(o) < 4 || len(o) > 5 {
		return statement{}, false
	}
	s := statement{}
	for k := range o {
		if k != "Effect" && k != "Principal" && k != "Action" && k != "Resource" && k != "Condition" {
			return s, false
		}
	}
	var okv bool
	s.effect, okv = o["Effect"].(string)
	if !okv || (s.effect != "Allow" && s.effect != "Deny") {
		return s, false
	}
	if s.principals, okv = parsePrincipals(o["Principal"]); !okv {
		return s, false
	}
	a, ok := o["Action"].([]any)
	if !ok || len(a) != 1 {
		return s, false
	}
	s.action, ok = a[0].(string)
	if !ok || (s.action != "tasks:Execute" && s.action != "runs:Create") {
		return s, false
	}
	r, ok := o["Resource"].([]any)
	if !ok || len(r) == 0 {
		return s, false
	}
	for _, item := range r {
		resource, ok := item.(string)
		if !ok || !validResource(s.action, resource, project) {
			return s, false
		}
		if s.action == "tasks:Execute" {
			_, tail, _ := strings.Cut(resource, "/tasks/")
			if tail == "*" {
				s.allTasks = true
			} else {
				id, _ := strconv.ParseInt(tail, 10, 64)
				s.tasks = append(s.tasks, id)
			}
		}
	}
	if c, exists := o["Condition"]; exists {
		co, ok := c.(map[string]any)
		if !ok || len(co) > 2 {
			return s, false
		}
		for k, v := range co {
			if k == "Environment" {
				s.environments, ok = parseIDs(v)
			} else if k == "Target" {
				s.targets, ok = parseIDs(v)
			} else {
				ok = false
			}
			if !ok {
				return s, false
			}
		}
	}
	return s, true
}

func parsePrincipals(v any) ([]principal, bool) {
	a, ok := v.([]any)
	if !ok || len(a) == 0 {
		return nil, false
	}
	out := make([]principal, 0, len(a))
	for _, x := range a {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		if s == "*" {
			out = append(out, principal{all: true})
			continue
		}
		parts := strings.Split(s, ":")
		if len(parts) != 2 || (parts[0] != "user" && parts[0] != "group") || !canonicalID(parts[1]) {
			return nil, false
		}
		n, _ := strconv.ParseInt(parts[1], 10, 64)
		out = append(out, principal{kind: parts[0], id: n})
	}
	return out, true
}

func parseIDs(v any) ([]int64, bool) {
	a, ok := v.([]any)
	if !ok || len(a) == 0 {
		return nil, false
	}
	r := make([]int64, 0, len(a))
	for _, x := range a {
		s, ok := x.(json.Number)
		if !ok || !canonicalID(string(s)) {
			return nil, false
		}
		n, e := strconv.ParseInt(string(s), 10, 64)
		if e != nil || n <= 0 {
			return nil, false
		}
		r = append(r, n)
	}
	return r, true
}

func canonicalID(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

func validResource(a, r string, p int64) bool {
	prefix := "projects/" + strconv.FormatInt(p, 10)
	if a == "runs:Create" {
		return r == prefix+"/custom"
	}
	return strings.HasPrefix(r, prefix+"/tasks/") && (r == prefix+"/tasks/*" || canonicalID(strings.TrimPrefix(r, prefix+"/tasks/")))
}

func hasDuplicate(raw []byte) bool {
	depth := 0
	var scan func(*json.Decoder) bool
	scan = func(d *json.Decoder) bool {
		depth++
		defer func() { depth-- }()
		if depth > 8 {
			return true
		}
		t, e := d.Token()
		if e != nil {
			return true
		}
		if del, ok := t.(json.Delim); ok && del == '{' {
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				s, ok := k.(string)
				if err != nil || !ok {
					return true
				}
				if seen[s] {
					return true
				}
				seen[s] = true
				if scan(d) {
					return true
				}
			}
			_, e = d.Token()
			return e != nil
		}
		if del, ok := t.(json.Delim); ok && del == '[' {
			for d.More() {
				if scan(d) {
					return true
				}
			}
			_, e = d.Token()
			return e != nil
		}
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	return scan(d)
}
