package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"os/user"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Systemd is restricted to numeric instances of the installed template.
// Control permits exercising the lifecycle without talking to a host manager.
type Systemd struct {
	GroupID int
	readUID func(int) int
	observe func(Observation) error
	lookup  func(context.Context, string, string) (bool, error)
	Control func(context.Context, ...string) (string, error)
}

func Installed(c Capability) (*Systemd, error) {
	if !c.Available {
		return nil, nil
	}
	if runtime.GOOS != "linux" || c.Backend != "systemd" {
		return nil, errors.New("unsupported runner backend")
	}
	group, err := user.LookupGroup("mangest-runs")
	if err != nil {
		return nil, err
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil || gid <= 0 {
		return nil, errors.New("invalid runner group")
	}
	return &Systemd{GroupID: gid, Control: systemctl, lookup: accountExists}, nil
}

func systemctl(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", append([]string{"--system", "--no-pager", "--no-ask-password"}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	cmd.WaitDelay = time.Second
	b, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("systemctl %s failed: %w", args[0], err)
	}
	return string(b), nil
}

func (m *Systemd) command(ctx context.Context, id int64, verb string) (string, error) {
	if m == nil || m.Control == nil || id <= 0 {
		return "", errors.New("invalid systemd runner")
	}
	args := []string{verb}
	limit := 2 * time.Second
	switch verb {
	case "show":
		args = append(args, "--all", "--property=ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,InvocationID")
	case "stop":
		limit = 12 * time.Second
	case "start", "reset-failed":
	default:
		return "", errors.New("invalid runner action")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return m.Control(ctx, append(args, fmt.Sprintf("mangest-run@%d.service", id))...)
}

var invocation = regexp.MustCompile(`^[a-f0-9]{32}$`)

type state struct {
	active, sub, result, invocation string
	code, status                    int
}

func (m *Systemd) show(ctx context.Context, id int64) (state, error) {
	raw, err := m.command(ctx, id, "show")
	if err != nil {
		return state{}, err
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		k, v, ok := strings.Cut(line, "=")
		_, seen := fields[k]
		if !ok || seen {
			return state{}, errors.New("invalid unit state")
		}
		fields[k] = v
	}
	s := state{active: fields["ActiveState"], sub: fields["SubState"], result: fields["Result"], invocation: fields["InvocationID"]}
	code, e := strconv.Atoi(fields["ExecMainCode"])
	status, e2 := strconv.Atoi(fields["ExecMainStatus"])
	if e != nil || e2 != nil || status < 0 || status > 255 || s.active == "" || s.sub == "" || s.result == "" {
		return state{}, errors.New("incomplete unit state")
	}
	s.code, s.status = code, status
	return s, nil
}

var ErrUnconfirmed = errors.New("runner unit stop not confirmed")
var ErrTimeout = errors.New("runner unit exceeded its time limit")
var ErrMemory = errors.New("runner unit exceeded its memory limit")

// Ready rejects stale instances before a handoff can consume an approval.
func (m *Systemd) Ready(ctx context.Context, id int64) error {
	st, err := m.show(ctx, id)
	if err != nil {
		return err
	}
	if st.active != "inactive" || st.sub != "dead" {
		return errors.New("runner unit is not idle")
	}
	if m.lookup != nil {
		return checkIdentity(ctx, id, m.lookup)
	}
	return nil
}

// Stop waits for the manager's control-group stop job, not just the main PID.
func (m *Systemd) Stop(id int64) error {
	ctx := context.Background()
	if _, err := m.command(ctx, id, "stop"); err != nil {
		return errors.Join(ErrUnconfirmed, err)
	}
	st, err := m.show(ctx, id)
	if err != nil {
		return errors.Join(ErrUnconfirmed, err)
	}
	if st.active == "failed" {
		if _, err = m.command(ctx, id, "reset-failed"); err != nil {
			return errors.Join(ErrUnconfirmed, err)
		}
		st, err = m.show(ctx, id)
	}
	if err != nil || st.active != "inactive" || st.sub != "dead" {
		return errors.Join(ErrUnconfirmed, err)
	}
	return nil
}

func (m *Systemd) monitor(ctx context.Context, id int64) (code int, err error) {
	// Type=exec: wait for start acknowledgement so an inactive unit cannot be
	// confused with a queued start. RemainAfterExit retains short-run results.
	if _, err := m.command(ctx, id, "start"); err != nil {
		return -1, err
	}
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	var seen string
	var observed *Observation
	// Do not publish an early sample if a later poll contradicts it.
	defer func() {
		if observed != nil && (err == nil || errors.Is(err, ErrMemory) || errors.Is(err, ErrTimeout)) {
			err = errors.Join(err, m.observe(*observed))
		}
	}()
	for {
		st, err := m.show(ctx, id)
		if err != nil {
			return -1, err
		}
		if seen != "" && st.invocation != seen {
			return -1, errors.New("runner invocation changed")
		}
		first := seen == ""
		seen = st.invocation
		switch st.active {
		case "active":
			if !invocation.MatchString(seen) || seen == strings.Repeat("0", 32) {
				return -1, errors.New("missing runner invocation")
			}
			if st.sub == "exited" && st.result == "success" && st.code == 1 && st.status == 0 {
				return 0, nil
			}
			if st.sub != "running" {
				return -1, errors.New("unexpected active runner state")
			}
			if first && m.observe != nil {
				observed = m.sample(ctx, id, seen)
			}
		case "failed", "inactive":
			switch st.result {
			case "timeout":
				return -1, ErrTimeout
			case "oom-kill":
				return -1, ErrMemory
			case "exit-code":
				if st.code == 1 && st.status != 0 {
					return st.status, nil
				}
			}
			return -1, errors.New("runner exited without a verified result")
		case "deactivating":
		default:
			return -1, errors.New("unknown runner state")
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-tick.C:
		}
	}
}
