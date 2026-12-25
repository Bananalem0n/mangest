package iam

import (
	"strings"
	"testing"
)

const scoped = `{"Version":"1","Statement":[
{"Effect":"Allow","Principal":["group:2"],"Action":["tasks:Execute"],"Resource":["projects/1/tasks/3"],"Condition":{"Environment":[1],"Target":[5]}},
{"Effect":"Allow","Principal":["user:7"],"Action":["tasks:Execute"],"Resource":["projects/1/tasks/4"],"Condition":{"Environment":[2],"Target":[6]}},
{"Effect":"Deny","Principal":["group:8"],"Action":["tasks:Execute"],"Resource":["projects/1/tasks/*"],"Condition":{"Target":[5]}}
]}`

func TestBoundaryCannotCombineGrants(t *testing.T) {
	p, err := Parse([]byte(scoped), 1)
	if err != nil {
		t.Fatal(err)
	}
	a, b := Target{ID: 5, EnvironmentID: 1}, Target{ID: 6, EnvironmentID: 2}
	if !p.Allows(7, []int64{2}, 3, []Target{a}) || !p.Allows(7, nil, 4, []Target{b}) {
		t.Fatal("missing exact grant")
	}
	for _, set := range [][]Target{nil, {b}, {a, b}, {{ID: 5, EnvironmentID: 2}}, {{ID: 6, EnvironmentID: 1}}} {
		if p.Allows(7, []int64{2}, 3, set) {
			t.Errorf("accepted mismatched scope: %+v", set)
		}
	}
	if p.Allows(7, []int64{2, 8}, 3, []Target{a}) || p.Allows(7, nil, 3, []Target{a}) || p.Allows(7, []int64{2}, 0, []Target{a}) {
		t.Fatal("ignored a deny, missing membership or custom launch")
	}
}

func TestBoundaryRejectsAmbiguousJSON(t *testing.T) {
	for _, replacement := range []string{`"effect":"Allow"`, `"Effect":"Deny","\u0045ffect":"Allow"`, `"Effect":"Allow","Condition":null`, `"Effect":"Allow","Extra":"private-marker"`} {
		raw := strings.Replace(scoped, `"Effect":"Allow"`, replacement, 1)
		if _, err := Parse([]byte(raw), 1); err == nil || strings.Contains(err.Error(), "private-marker") {
			t.Error("accepted ambiguous data or echoed payload")
		}
	}
}
