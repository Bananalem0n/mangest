package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const inactive = "ActiveState=inactive\nSubState=dead\nResult=success\nExecMainCode=0\nExecMainStatus=0\nInvocationID=\n"

func TestUnitControl(t *testing.T) {
	for _, scenario := range []string{"malformed", "bad invocation", "failed", "changed", "exit", "reset failed", "still active"} {
		t.Run(scenario, func(t *testing.T) {
			shows, resets := 0, 0
			m := &Systemd{Control: func(ctx context.Context, argv ...string) (string, error) {
				if _, ok := ctx.Deadline(); !ok || argv[len(argv)-1] != "mangest-run@42.service" {
					t.Fatal("unbounded or incorrect command")
				}
				switch argv[0] {
				case "stop", "start":
					return "", nil
				case "reset-failed":
					resets++
					if scenario == "reset failed" {
						return "", errors.New("denied")
					}
					return "", nil
				case "show":
					shows++
					running := "ActiveState=active\nSubState=running\nResult=success\nExecMainCode=0\nExecMainStatus=0\nInvocationID=" + strings.Repeat("1", 32) + "\n"
					switch scenario {
					case "bad invocation":
						return strings.ReplaceAll(running, strings.Repeat("1", 32), "garbage"), nil
					case "changed":
						if shows == 1 {
							return running, nil
						}
						return strings.ReplaceAll(running, strings.Repeat("1", 32), strings.Repeat("2", 32)), nil
					case "still active":
						return running, nil
					case "malformed":
						return inactive + "Result=success\n", nil
					default:
						if resets > 0 {
							return inactive, nil
						}
						return "ActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainCode=1\nExecMainStatus=2\nInvocationID=" + strings.Repeat("1", 32), nil
					}
				}
				t.Fatal(argv)
				return "", nil
			}}
			switch scenario {
			case "failed":
				if err := m.Stop(42); err != nil || resets != 1 || shows != 2 {
					t.Fatal(err, resets, shows)
				}
			case "reset failed", "still active":
				if err := m.Stop(42); !errors.Is(err, ErrUnconfirmed) {
					t.Fatal(err)
				}
			case "exit":
				if n, err := m.monitor(t.Context(), 42); err != nil || n != 2 {
					t.Fatal(n, err)
				}
			default:
				if _, err := m.monitor(t.Context(), 42); err == nil {
					t.Fatal("accepted invalid state")
				}
			}
		})
	}
}
