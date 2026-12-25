package api

import (
	"context"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"mangest/internal/sandbox"
)

type healthResponse struct {
	Status                 string  `json:"status"`
	Version                string  `json:"version"`
	GitVersion             *string `json:"git_version"`
	AnsibleVersion         *string `json:"ansible_version"`
	AnsiblePlaybookPresent bool    `json:"ansible_playbook_present"`
	// StuckRuns lists the runs an earlier mangest left running whose
	// processes this one has not been able to stop (docs/api-slice-2.md,
	// Health).
	StuckRuns       []int64         `json:"stuck_runs"`
	RunnerIsolation RunnerIsolation `json:"runner_isolation"`
}

// RunnerIsolation is health's runner_isolation (docs/api-isolation.md).
type RunnerIsolation struct {
	Mode      sandbox.Mode `json:"mode"`
	Backend   string       `json:"backend"`
	Available bool         `json:"available"`
	// Isolated: runs go inside the backend.
	Isolated bool   `json:"isolated"`
	Reason   string `json:"reason"`
}

// NewRunnerIsolation reports a mode and a capability. The capability's
// reason is fixed text naming no path or user.
func NewRunnerIsolation(mode sandbox.Mode, c sandbox.Capability) RunnerIsolation {
	return RunnerIsolation{Mode: mode, Backend: c.Backend, Available: c.Available,
		Isolated: sandbox.Decide(mode, c).Use, Reason: c.Reason}
}

// health looks the tools up on every call, so installing one while mangest
// runs shows at once.
func (s *Server) health(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	git := toolVersion(ctx, "git", parseGitVersion)
	ansible := toolVersion(ctx, "ansible", parseAnsibleVersion)
	if ctx.Err() != nil {
		// A probe that was stopped would read as a missing tool.
		return context.Cause(ctx)
	}
	_, playbookErr := exec.LookPath("ansible-playbook")
	resp := healthResponse{
		Status:                 "ok",
		Version:                s.version,
		GitVersion:             git,
		AnsibleVersion:         ansible,
		AnsiblePlaybookPresent: playbookErr == nil,
		StuckRuns:              []int64{},
		RunnerIsolation:        s.isolation,
	}
	if s.runs != nil {
		resp.StuckRuns = s.runs.StuckRuns()
	}
	if git == nil || ansible == nil || !resp.AnsiblePlaybookPresent || len(resp.StuckRuns) > 0 {
		resp.Status = "degraded"
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

// toolVersion runs "<name> --version" from PATH and parses its output. It is
// nil when the program is missing, fails, or prints something unexpected,
// and when ctx has ended, in which case it starts nothing.
func toolVersion(ctx context.Context, name string, parse func(string) string) *string {
	if ctx.Err() != nil {
		return nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	killGroupOnCancel(cmd)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	v := parse(string(out))
	if v == "" {
		return nil
	}
	return &v
}

var (
	gitVersionLine        = regexp.MustCompile(`^git version (\S+)`)
	ansibleCoreVersion    = regexp.MustCompile(`^ansible \[core ([^\]\s]+)\]`)
	ansibleClassicVersion = regexp.MustCompile(`^ansible (\d\S*)$`)
)

// parseGitVersion reads "git version 2.54.0 (Apple Git-157)".
func parseGitVersion(out string) string {
	if m := gitVersionLine.FindStringSubmatch(firstLine(out)); m != nil {
		return m[1]
	}
	return ""
}

// parseAnsibleVersion reads "ansible [core 2.21.4]", or "ansible 2.9.27"
// from releases before ansible-core.
func parseAnsibleVersion(out string) string {
	line := firstLine(out)
	if m := ansibleCoreVersion.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	if m := ansibleClassicVersion.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}
