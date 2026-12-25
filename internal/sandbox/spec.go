package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"mangest/internal/ansible"
)

// Spec deliberately cannot name an executable, arbitrary options, environment
// variables, credential contents, or paths on the service side of the mount boundary.
type Spec struct {
	Read          *readSpec `json:"read,omitempty"`
	Playbook      string    `json:"playbook"`
	Tags          []string  `json:"tags"`
	SkipTags      []string  `json:"skip_tags"`
	Config        bool      `json:"config"`
	Check         bool      `json:"check"`
	Diff          bool      `json:"diff"`
	SSH           bool      `json:"ssh"`
	CredentialRun int64     `json:"credential_run,omitempty"`
	SecretVars    bool      `json:"secret_vars,omitempty"`
	BecomeOverlay bool      `json:"become_overlay,omitempty"`
	// File is a followed inventory file of the run's own repository,
	// relative to /work/src. Its limit, overlay, settings and unusable
	// vault password are then always in /work/ro, as for a direct run.
	File string `json:"file,omitempty"`
}

const Artifacts = "/work/artifacts"
const maxSpec = 64 << 10

var tag = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
var errSpec = errors.New("invalid runner specification")

func (s Spec) Call() ansible.PlaybookCall {
	c := ansible.PlaybookCall{Dir: "/work/src", Playbook: s.Playbook, Inventory: "/work/ro/inventory.json", ExtraVars: "/work/ro/args.json", KnownHostsFile: "/work/ro/known_hosts", Tags: s.Tags, SkipTags: s.SkipTags, Check: s.Check, Diff: s.Diff, SSH: s.SSH}
	// A directory LoadCredential=run:... prefixes each filename with run_.
	prefix := fmt.Sprintf("/run/credentials/mangest-run@%d.service/run_", s.CredentialRun)
	if s.SecretVars {
		c.SecretExtraVars = prefix + "secret_args.json"
	}
	if s.BecomeOverlay {
		c.Overlay = prefix + "become_hosts.yml"
	}
	if s.Config {
		c.Config = "/work/src/ansible.cfg"
	}
	if s.File != "" {
		// The same files a direct run from a followed file is given
		// (runs.fromFile), with the key path the unit's credential has.
		c.Inventory = "/work/src/" + s.File
		c.Limit = "/work/ro/limit"
		c.Overlay = "/work/ro/overlay.yml"
		c.Settings = "/work/ro/settings.json"
		c.VaultFile = "/work/ro/vault-password"
	}
	return c
}

// validFile accepts only a YAML inventory path that Ansible cannot read as
// a host list or an option.
func validFile(s Spec) bool {
	return readPath(s.File) && (strings.HasSuffix(s.File, ".yml") || strings.HasSuffix(s.File, ".yaml")) && s.SSH && !s.BecomeOverlay
}

func decodeSpec(b []byte) ([]string, []string, error) {
	var s Spec
	if len(b) > maxSpec || json.Unmarshal(b, &s) != nil {
		return nil, nil, errSpec
	}
	// Only the canonical encoding produced by mangest, including no duplicate keys.
	canonical, err := json.Marshal(s)
	if err != nil || !bytes.Equal(canonical, b) {
		return nil, nil, errSpec
	}
	if s.CredentialRun < 0 || (s.CredentialRun > 0) != (s.SecretVars || s.BecomeOverlay) || s.BecomeOverlay && !s.SSH {
		return nil, nil, errSpec
	}
	if s.Read != nil {
		// Only fixed SSH checks receive a read key, never a playbook credential.
		if s.Playbook != "" || s.Tags != nil || s.SkipTags != nil || s.SSH || s.Diff || s.Check || s.CredentialRun != 0 || s.File != "" {
			return nil, nil, errSpec
		}
		return s.Read.command(s.Config)
	}
	if s.File != "" && !validFile(s) {
		return nil, nil, errSpec
	}
	if !filepath.IsLocal(s.Playbook) || filepath.Clean(s.Playbook) != s.Playbook || s.Playbook == "." || strings.ContainsAny(s.Playbook, "\\\x00\r\n") {
		return nil, nil, errSpec
	}
	for _, list := range [][]string{s.Tags, s.SkipTags} {
		for _, v := range list {
			if !tag.MatchString(v) {
				return nil, nil, errSpec
			}
		}
	}
	argv, env, err := s.Call().UnitCommand()
	// SSH keys live in inventory, not a command option. Apply the same
	// callback restrictions as calls with secret variables or an overlay.
	// A followed file's limit already sets them (PlaybookCall.env).
	if s.SSH && !s.SecretVars && !s.BecomeOverlay && s.File == "" {
		env = append(env, "ANSIBLE_CALLBACKS_ENABLED=ansible.builtin.default", "ANSIBLE_CALLBACK_RESULT_FORMAT=json")
	}
	if s.BecomeOverlay {
		env = append(env, "ANSIBLE_INVENTORY_ANY_UNPARSED_IS_FAILED=True")
	}
	return argv, env, err
}
