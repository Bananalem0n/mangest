package iam

import (
	"errors"
)

var (
	ErrDenied   = errors.New("iam: denied")
	ErrInvalid  = errors.New("iam: invalid policy")
	ErrConflict = errors.New("iam: policy conflict")
)

type Target struct{ ID, EnvironmentID int64 }

type Policy struct {
	statements []statement
}
type statement struct {
	effect                string
	principals            []principal
	action                string
	tasks                 []int64
	allTasks              bool
	environments, targets []int64
}
type principal struct {
	kind string
	id   int64
	all  bool
}

func (p *Policy) Allows(user int64, groups []int64, task int64, targets []Target) bool {
	if p == nil || user <= 0 || task < 0 || len(targets) == 0 {
		return false
	}
	for _, target := range targets {
		if target.ID <= 0 || target.EnvironmentID <= 0 {
			return false
		}
		allowed := false
		for _, s := range p.statements {
			if !matchesPrincipal(s.principals, user, groups) || !s.matchesTask(task) ||
				(len(s.environments) > 0 && !contains(s.environments, target.EnvironmentID)) ||
				(len(s.targets) > 0 && !contains(s.targets, target.ID)) {
				continue
			}
			if s.effect == "Deny" {
				return false
			}
			allowed = true
		}
		if !allowed {
			return false
		}
	}
	return true
}

func matchesPrincipal(ps []principal, user int64, groups []int64) bool {
	for _, p := range ps {
		if p.all || (p.kind == "user" && p.id == user) || (p.kind == "group" && contains(groups, p.id)) {
			return true
		}
	}
	return false
}

func (s statement) matchesTask(task int64) bool {
	if task == 0 {
		return s.action == "runs:Create"
	}
	return s.action == "tasks:Execute" && (s.allTasks || contains(s.tasks, task))
}

func contains(xs []int64, v int64) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
