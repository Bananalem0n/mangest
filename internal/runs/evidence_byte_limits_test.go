package runs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"mangest/internal/tasks"
)

// TestEvidenceProducerByteLimits exercises the real cis-check-sign-in
// Jinja evidence builder on synthetic long multibyte observations, verifies
// every produced control field is valid UTF-8 within the byte caps (observed
// <= 300, expected <= 200) and accepted by JudgeFindings, and confirms Go still
// rejects oversized raw reports.
func TestEvidenceProducerByteLimits(t *testing.T) {
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Fatalf("ansible-playbook is not on PATH: %v", err)
	}

	playbook := filepath.Join("..", "..", "examples", "home-servers", "playbooks", "cis-check-sign-in.yml")
	fixtureVars := filepath.Join("..", "..", "scripts", "testdata", "home-servers", "sign-in-ubuntu-2404-evidence.yml")
	taskPath := filepath.Join("..", "..", "examples", "home-servers", ".mangest", "tasks", "cis-check-sign-in.yml")

	taskBytes, err := os.ReadFile(taskPath)
	if err != nil {
		t.Fatalf("read task definition: %v", err)
	}
	taskDef, err := tasks.ReadFile(taskBytes)
	if err != nil {
		t.Fatalf("parse task definition: %v", err)
	}
	if taskDef.Evidence == nil {
		t.Fatal("cis-check-sign-in task has no evidence catalog")
	}
	cat := taskDef.Evidence

	runProducer := func(t *testing.T, overrides map[string]any) []byte {
		t.Helper()
		tmp := t.TempDir()
		overridePath := filepath.Join(tmp, "overrides.json")
		rawOverrides, err := json.Marshal(overrides)
		if err != nil {
			t.Fatalf("marshal overrides: %v", err)
		}
		if err := os.WriteFile(overridePath, rawOverrides, 0o600); err != nil {
			t.Fatalf("write overrides: %v", err)
		}

		artifactsDir := filepath.Join(tmp, "artifacts")
		if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
			t.Fatalf("mkdir artifacts: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		cmd := exec.CommandContext(ctx, "ansible-playbook",
			"-i", "localhost,",
			"-c", "local",
			"--tags", "judge",
			"-e", "@"+fixtureVars,
			"-e", "@"+overridePath,
			"-e", "mangest_artifacts_dir="+artifactsDir,
			playbook,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			var exitErr *exec.ExitError
			// cis-check-sign-in fails with rc 2 when any control is not met,
			// after writing the control evidence artifact.
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
				t.Fatalf("ansible-playbook failed (%v):\n%s", err, out)
			}
		}

		evidencePath := filepath.Join(artifactsDir, EvidenceArtifactsDir, "localhost.json")
		raw, err := os.ReadFile(evidencePath)
		if err != nil {
			t.Fatalf("read produced evidence %s: %v\nansible output:\n%s", evidencePath, err, out)
		}
		return raw
	}

	type producedControl struct {
		ID       string `json:"id"`
		Outcome  string `json:"outcome"`
		Observed string `json:"observed"`
		Expected string `json:"expected"`
	}

	assertProducedWithinLimits := func(t *testing.T, raw []byte, wantControlIDs ...string) map[string]producedControl {
		t.Helper()
		var doc struct {
			Controls []producedControl `json:"controls"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal produced evidence: %v\n%s", err, raw)
		}
		byID := make(map[string]producedControl, len(doc.Controls))
		for _, c := range doc.Controls {
			byID[c.ID] = c
			if !utf8.ValidString(c.Observed) {
				t.Errorf("control %s observed is not valid UTF-8: %q", c.ID, c.Observed)
			}
			if strings.ContainsRune(c.Observed, utf8.RuneError) {
				t.Errorf("control %s observed contains replacement character: %q", c.ID, c.Observed)
			}
			if len(c.Observed) > MaxObservedBytes {
				t.Errorf("control %s observed is %d bytes (> %d): %q", c.ID, len(c.Observed), MaxObservedBytes, c.Observed)
			}
			if !utf8.ValidString(c.Expected) {
				t.Errorf("control %s expected is not valid UTF-8: %q", c.ID, c.Expected)
			}
			if strings.ContainsRune(c.Expected, utf8.RuneError) {
				t.Errorf("control %s expected contains replacement character: %q", c.ID, c.Expected)
			}
			if len(c.Expected) > MaxExpectedBytes {
				t.Errorf("control %s expected is %d bytes (> %d): %q", c.ID, len(c.Expected), MaxExpectedBytes, c.Expected)
			}
		}
		for _, id := range wantControlIDs {
			if _, ok := byID[id]; !ok {
				t.Errorf("missing expected control %q in produced evidence", id)
			}
		}

		parsed, reason, detail := JudgeFindings(raw, cat, "localhost")
		if reason != "" {
			t.Fatalf("JudgeFindings rejected producer output: reason=%q detail=%q", reason, detail)
		}
		if len(parsed.Controls) == 0 {
			t.Fatal("JudgeFindings returned zero controls")
		}
		return byID
	}

	t.Run("long multibyte check text and file rights observation", func(t *testing.T) {
		longBanner := "/etc/issue-" + strings.Repeat("€", 150) // 450 bytes of 3-byte UTF-8 runes
		longCfgPath := "/etc/ssh/sshd_config.d/" + strings.Repeat("é", 200) + ".conf"
		raw := runProducer(t, map[string]any{
			"sshd_settings": map[string]any{
				"rc": 0,
				"stdout_lines": []string{
					"usepam yes",
					"logingracetime 60",
					"x11forwarding no",
					"maxauthtries 6",
					"banner " + longBanner,
				},
			},
			"ssh_files": map[string]any{
				"files": []map[string]any{
					{
						"path":    longCfgPath,
						"mode":    "0644",
						"pw_name": "root",
						"gr_name": "root",
						"rusr":    true,
						"wusr":    true,
						"xusr":    false,
						"rgrp":    true,
						"wgrp":    false,
						"xgrp":    false,
						"roth":    true,
						"woth":    false,
						"xoth":    false,
						"isuid":   false,
						"isgid":   false,
					},
				},
			},
		})
		byID := assertProducedWithinLimits(t, raw, "ssh-banner", "ssh-file-rights-config")

		const bannerPrefix = "SSH shows a banner: Banner is /etc/issue-"
		wantBanner := bannerPrefix + strings.Repeat("€", (MaxObservedBytes-len(bannerPrefix))/3)
		if got := byID["ssh-banner"].Observed; got != wantBanner {
			t.Errorf("ssh-banner observed = %q (%d bytes), want %q (%d bytes)", got, len(got), wantBanner, len(wantBanner))
		}

		const cfgPrefix = "/etc/ssh/sshd_config.d/"
		wantCfg := cfgPrefix + strings.Repeat("é", (MaxObservedBytes-len(cfgPrefix))/2)
		if got := byID["ssh-file-rights-config"].Observed; got != wantCfg {
			t.Errorf("ssh-file-rights-config observed = %q (%d bytes), want %q (%d bytes)", got, len(got), wantCfg, len(wantCfg))
		}
	})

	t.Run("long multibyte sshd stderr observation", func(t *testing.T) {
		raw := runProducer(t, map[string]any{
			"sshd_settings": map[string]any{
				"rc":     1,
				"stderr": strings.Repeat("€", 150),
			},
		})
		byID := assertProducedWithinLimits(t, raw, "ssh-maxauthtries", "ssh-banner")

		const stderrPrefix = "The SSH server settings: sshd -T did not answer: "
		wantStderr := stderrPrefix + strings.Repeat("€", (MaxObservedBytes-len(stderrPrefix))/3)
		for _, id := range []string{"ssh-maxauthtries", "ssh-banner"} {
			if got := byID[id].Observed; got != wantStderr {
				t.Errorf("%s observed = %q (%d bytes), want %q (%d bytes)", id, got, len(got), wantStderr, len(wantStderr))
			}
		}
	})

	t.Run("long multibyte expected phrase", func(t *testing.T) {
		const expPrefix = "banner-"
		raw := runProducer(t, map[string]any{
			"evidence_expected": map[string]string{
				"ssh-banner": expPrefix + strings.Repeat("€", 100),
			},
		})
		byID := assertProducedWithinLimits(t, raw, "ssh-banner")

		wantExpected := expPrefix + strings.Repeat("€", (MaxExpectedBytes-len(expPrefix))/3)
		if got := byID["ssh-banner"].Expected; got != wantExpected {
			t.Errorf("ssh-banner expected = %q (%d bytes), want %q (%d bytes)", got, len(got), wantExpected, len(wantExpected))
		}
	})

	t.Run("go rejects oversized raw reports against catalog", func(t *testing.T) {
		makeRaw := func(obs, exp string) []byte {
			b, err := json.Marshal(map[string]any{
				"format":   tasks.EvidenceFormat,
				"check":    cat.Check,
				"revision": cat.Revision,
				"host":     "localhost",
				"platform": map[string]string{"distribution": "Ubuntu", "version": "24.04"},
				"controls": []map[string]string{
					{"id": "ssh-banner", "outcome": OutcomeMet, "observed": obs, "expected": exp},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			return b
		}

		oversizedObserved := strings.Repeat("x", MaxObservedBytes-2) + "€" // 301 bytes
		if _, reason, _ := JudgeFindings(makeRaw(oversizedObserved, "banner file set"), cat, "localhost"); reason != ReasonControlInvalid {
			t.Errorf("oversized observed (%d bytes): got reason %q, want %q", len(oversizedObserved), reason, ReasonControlInvalid)
		}

		oversizedExpected := strings.Repeat("x", MaxExpectedBytes-2) + "€" // 201 bytes
		if _, reason, _ := JudgeFindings(makeRaw("banner set", oversizedExpected), cat, "localhost"); reason != ReasonControlInvalid {
			t.Errorf("oversized expected (%d bytes): got reason %q, want %q", len(oversizedExpected), reason, ReasonControlInvalid)
		}
	})
}
