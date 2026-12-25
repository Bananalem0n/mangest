package iam

func (p *Policy) References() (users, groups, tasks, environments, servers []int64) {
	if p == nil {
		return
	}
	for _, s := range p.statements {
		for _, x := range s.principals {
			if x.kind == "user" {
				users = appendUnique(users, x.id)
			}
			if x.kind == "group" {
				groups = appendUnique(groups, x.id)
			}
		}
		tasks = appendAll(tasks, s.tasks)
		environments = appendAll(environments, s.environments)
		servers = appendAll(servers, s.targets)
	}
	return
}

func appendUnique(a []int64, v int64) []int64 {
	for _, x := range a {
		if x == v {
			return a
		}
	}
	return append(a, v)
}

func appendAll(a, b []int64) []int64 {
	for _, v := range b {
		a = appendUnique(a, v)
	}
	return a
}
