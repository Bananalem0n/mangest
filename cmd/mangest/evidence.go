package main

import (
	"context"
	"errors"
	"strconv"

	"mangest/internal/access"
	"mangest/internal/runs"
	"mangest/internal/standards"
)

var errBadEvidenceMaxKiB = errors.New("mangest: --evidence-max-kib must be a whole number between 64 and 8192.")

type standardsMemberAdapter struct {
	access *access.Service
}

func (a standardsMemberAdapter) Members(ctx context.Context, project int64) ([]standards.Member, error) {
	list, err := a.access.Members(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]standards.Member, len(list))
	for i, m := range list {
		out[i] = standards.Member{ID: m.User.ID, Name: m.User.DisplayName}
	}
	return out, nil
}

func parseEvidenceMaxBytes(raw string) (int64, error) {
	if raw == "" {
		return 0, errBadEvidenceMaxKiB
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errBadEvidenceMaxKiB
		}
	}
	kib, err := strconv.Atoi(raw)
	if err != nil || kib < runs.MinEvidenceMaxKiB || kib > runs.MaxEvidenceMaxKiB {
		return 0, errBadEvidenceMaxKiB
	}
	return int64(kib) << 10, nil
}
