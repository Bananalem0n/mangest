package revisions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Stage S3 (docs/api-execution.md, 8.1): the comparison a reviewer
// sees between the approved revision and the one asked for. It informs; it
// never decides what approval needs.

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func with(base map[string]string, change map[string]string, remove ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range change {
		out[k] = v
	}
	for _, k := range remove {
		delete(out, k)
	}
	return out
}

const sitePlaybook = `- name: Site
  hosts: all
  vars_files:
    - vars/common.yml
  roles:
    - web
  tasks:
    - ansible.builtin.include_tasks: tasks/extra.yml
`

var baseFiles = map[string]string{
	"playbooks/site.yml":               sitePlaybook,
	"playbooks/tasks/extra.yml":        "- ansible.builtin.debug: {msg: hi}\n",
	"playbooks/vars/common.yml":        "region: eu\n",
	"roles/web/tasks/main.yml":         "- ansible.builtin.template: {src: site.conf.j2, dest: /etc/site.conf}\n",
	"roles/web/templates/site.conf.j2": "workers 2\n",
	"roles/unused/tasks/main.yml":      "- ansible.builtin.debug: {msg: unused}\n",
	"group_vars/all.yml":               "nginx_workers: 2\napi_password: hunter2-old\n",
	"ansible.cfg":                      "[defaults]\nforks = 5\n",
	"README.md":                        "# repo\n",
	"docs/howto.md":                    "how\n",
	"inventory/prod.ini":               "[web]\nweb-1 ansible_host=10.0.0.1\nhidden-1 ansible_host=10.0.0.9\n",
	".mangest/tasks/site.yml":          "name: Site\n",
	"scripts/other.yml":                "- hosts: all\n",
	"playbooks/templates/motd.txt":     "hello\n",
}

func compare(t *testing.T, base, cand map[string]string, visible ...string) Impact {
	t.Helper()
	in := CompareInput{Candidate: tree(t, cand), Playbook: "playbooks/site.yml", BasePlaybook: "playbooks/site.yml",
		Inventories: []string{"inventory/prod.ini"}, VisibleHosts: map[string]bool{}}
	if base != nil {
		in.Base = tree(t, base)
	}
	for _, h := range visible {
		in.VisibleHosts[h] = true
	}
	imp, err := Compare(in)
	if err != nil {
		t.Fatal(err)
	}
	return imp
}

func fileOf(imp Impact, path string) *FileChange {
	for i := range imp.Files {
		if imp.Files[i].Path == path {
			return &imp.Files[i]
		}
	}
	return nil
}

// Each changed path is classified, and how the playbook reaches it is said
// conservatively: a path mangest found no reference to is "not traced",
// never "unused".
func TestCompareClassifiesAndTraces(t *testing.T) {
	cand := with(baseFiles, map[string]string{
		"roles/web/templates/site.conf.j2": "workers 4\n",
		"group_vars/all.yml":               "nginx_workers: 4\napi_password: hunter2-new\ntls_min: '1.2'\n",
		"ansible.cfg":                      "[defaults]\nforks = 5\ntimeout = 30\n",
		"README.md":                        "# repo, edited\n",
		"roles/unused/tasks/main.yml":      "- ansible.builtin.debug: {msg: still unused}\n",
		"playbooks/vars/common.yml":        "region: us\n",
		".mangest/tasks/site.yml":          "name: Site, renamed\n",
		"scripts/new.yml":                  "- hosts: all\n",
	}, "docs/howto.md")
	imp := compare(t, baseFiles, cand)
	if !imp.Compared {
		t.Fatal("not compared")
	}
	want := map[string][3]string{
		"roles/web/templates/site.conf.j2": {ChangeModified, ClassCode, ReachTraced},
		"group_vars/all.yml":               {ChangeModified, ClassVariables, ReachImplicit},
		"ansible.cfg":                      {ChangeModified, ClassConfig, ReachImplicit},
		"README.md":                        {ChangeModified, ClassDocumentation, ReachNotTraced},
		"docs/howto.md":                    {ChangeRemoved, ClassDocumentation, ReachNotTraced},
		"roles/unused/tasks/main.yml":      {ChangeModified, ClassCode, ReachNotTraced},
		"playbooks/vars/common.yml":        {ChangeModified, ClassVariables, ReachTraced},
		".mangest/tasks/site.yml":          {ChangeModified, ClassTaskFile, ReachNotTraced},
		"scripts/new.yml":                  {ChangeAdded, ClassCode, ReachNotTraced},
	}
	for p, w := range want {
		f := fileOf(imp, p)
		if f == nil {
			t.Errorf("%s: not listed", p)
			continue
		}
		if got := [3]string{f.Change, f.Class, f.Reach}; got != w {
			t.Errorf("%s = %v, want %v", p, got, w)
		}
	}
	if len(imp.Files) != len(want) {
		t.Errorf("%d files listed, want %d: %+v", len(imp.Files), len(want), imp.Files)
	}
	gv := fileOf(imp, "group_vars/all.yml")
	if gv.Keys == nil || !slices.Equal(gv.Keys.Added, []string{"tls_min"}) || !slices.Equal(gv.Keys.Changed, []string{"api_password", "nginx_workers"}) {
		t.Errorf("group_vars keys = %+v", gv.Keys)
	}
	cfg := fileOf(imp, "ansible.cfg")
	if cfg.Keys == nil || !slices.Equal(cfg.Keys.Added, []string{"defaults.timeout"}) {
		t.Errorf("ansible.cfg keys = %+v", cfg.Keys)
	}
	if len(imp.Labels) != 1 || imp.Labels[0] != LabelConfigChanged {
		t.Errorf("labels = %v, want only config_changed", imp.Labels)
	}
	if len(imp.Unknown) != 0 {
		t.Errorf("unknown = %v, want none", imp.Unknown)
	}
	// Never a value, a digest or any 64-character hex string.
	raw, _ := json.Marshal(imp)
	for _, bad := range []string{"hunter2", "10.0.0.1", "workers 4", "region: us"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("the comparison shows %q: %s", bad, raw)
		}
	}
	if hex := regexp.MustCompile(`[0-9a-f]{64}`).FindString(string(raw)); hex != "" {
		t.Errorf("the comparison shows a 64-character hex string %s", hex)
	}
}

// Labels are guesses from paths: variables only, documentation only.
func TestCompareLabels(t *testing.T) {
	vars := compare(t, baseFiles, with(baseFiles, map[string]string{"group_vars/all.yml": "nginx_workers: 8\napi_password: hunter2-old\n"}))
	if !slices.Equal(vars.Labels, []string{LabelVariablesOnly}) {
		t.Errorf("variables: labels = %v", vars.Labels)
	}
	docs := compare(t, baseFiles, with(baseFiles, map[string]string{"README.md": "# new\n"}))
	if !slices.Equal(docs.Labels, []string{LabelDocumentationOnly}) {
		t.Errorf("documentation: labels = %v", docs.Labels)
	}
	play := compare(t, baseFiles, with(baseFiles, map[string]string{"playbooks/site.yml": sitePlaybook + "    - ansible.builtin.debug: {msg: more}\n"}))
	if f := fileOf(play, "playbooks/site.yml"); f == nil || f.Reach != ReachPlaybook {
		t.Errorf("playbook change = %+v", f)
	}
	if !slices.Equal(play.Labels, []string{LabelPlaybookChanged}) {
		t.Errorf("playbook: labels = %v", play.Labels)
	}
	same := compare(t, baseFiles, baseFiles)
	if len(same.Files) != 0 || !slices.Equal(same.Labels, []string{LabelNoFileChanges}) {
		t.Errorf("same files: %+v", same)
	}
}

// What mangest cannot compare is unknown: an encrypted file (changed or
// not, never what), a variables file it cannot read, a link leaving the
// repository. Each needs accepting; none shows content.
func TestCompareUnknowns(t *testing.T) {
	vault := "$ANSIBLE_VAULT;1.1;AES256\n6162636465\n"
	base := with(baseFiles, map[string]string{"group_vars/vault.yml": vault})
	cand := with(base, map[string]string{"group_vars/vault.yml": "$ANSIBLE_VAULT;1.1;AES256\n6566676869\n", "host_vars/web-1.yml": "a: [unclosed\n"})
	dir := tree(t, cand)
	if err := os.Symlink("/etc", filepath.Join(dir, "roles", "web", "files")); err != nil {
		t.Fatal(err)
	}
	imp, err := Compare(CompareInput{Base: tree(t, base), Candidate: dir, Playbook: "playbooks/site.yml", BasePlaybook: "playbooks/site.yml"})
	if err != nil {
		t.Fatal(err)
	}
	whats := []string{}
	for _, u := range imp.Unknown {
		whats = append(whats, u.What)
	}
	slices.Sort(whats)
	if want := []string{"group_vars/vault.yml", "host_vars/web-1.yml", "roles/web/files"}; !slices.Equal(whats, want) {
		t.Errorf("unknown = %v, want %v", imp.Unknown, want)
	}
	if f := fileOf(imp, "group_vars/vault.yml"); f == nil || !f.Encrypted || f.Keys != nil {
		t.Errorf("vault file = %+v, want encrypted with no keys", f)
	}
	raw, _ := json.Marshal(imp)
	if strings.Contains(string(raw), "6566676869") || strings.Contains(string(raw), "/etc") {
		t.Errorf("the comparison shows encrypted content or a link's target: %s", raw)
	}
	// A first request compares nothing; a link leaving the repository is
	// still unknown, since its files are not part of the revision.
	first, err := Compare(CompareInput{Candidate: dir, Playbook: "playbooks/site.yml"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Compared || len(first.Unknown) != 1 || first.Unknown[0].What != "roles/web/files" {
		t.Errorf("first request = compared %v, unknown %v", first.Compared, first.Unknown)
	}
	if !slices.Contains(first.Dependencies.Files, "roles/web/tasks/main.yml") || !slices.Contains(first.Dependencies.Files, "playbooks/vars/common.yml") {
		t.Errorf("dependencies = %v", first.Dependencies.Files)
	}
}

// A file named through a variable makes the tracing incomplete, said
// plainly; nothing is called unused because of it.
func TestCompareDynamicIncludeIsIncomplete(t *testing.T) {
	cand := with(baseFiles, map[string]string{"playbooks/site.yml": sitePlaybook + "    - ansible.builtin.include_tasks: \"{{ which }}.yml\"\n    - ansible.builtin.import_role: {name: missing}\n"})
	imp := compare(t, baseFiles, cand)
	if imp.Dependencies.Complete || len(imp.Dependencies.Notes) != 2 {
		t.Errorf("dependencies = %+v, want incomplete with two notes", imp.Dependencies)
	}
}

// A review's fingerprint covers the comparison, so the same two trees must
// always compare the same, whatever order Go walks its maps in.
func TestCompareIsTheSameEveryTime(t *testing.T) {
	files := with(baseFiles, map[string]string{
		"playbooks/site.yml": "- ansible.builtin.import_playbook: ../other/more.yml\n" + sitePlaybook +
			"    - ansible.builtin.include_tasks: \"{{ a }}.yml\"\n",
		"other/more.yml": "- hosts: all\n  tasks:\n    - ansible.builtin.include_tasks: \"{{ b }}.yml\"\n    - ansible.builtin.include_tasks: tasks/x.yml\n" +
			"    - ansible.builtin.import_role: {name: nowhere}\n",
		"other/tasks/x.yml": "- ansible.builtin.debug: {msg: x}\n",
	})
	base, cand := tree(t, baseFiles), tree(t, files)
	var first string
	for i := 0; i < 20; i++ {
		imp, err := Compare(CompareInput{Base: base, Candidate: cand, Playbook: "playbooks/site.yml", BasePlaybook: "playbooks/site.yml"})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(imp)
		if i == 0 {
			first = string(raw)
			if !slices.Contains(imp.Dependencies.Files, "other/tasks/x.yml") || len(imp.Dependencies.Notes) != 3 {
				t.Fatalf("dependencies = %+v", imp.Dependencies)
			}
		} else if string(raw) != first {
			t.Fatalf("comparison %d differs from the first:\n%s\n%s", i, raw, first)
		}
	}
}

// The followed inventory file: hosts added, removed or changed, by name,
// only for hosts the viewer may see; the others are counted.
func TestCompareInventoryHosts(t *testing.T) {
	cand := with(baseFiles, map[string]string{"inventory/prod.ini": "[web]\nweb-1 ansible_host=10.0.0.2\nweb-2 ansible_host=10.0.0.3\nsecret-host ansible_host=10.9.9.9\n"})
	imp := compare(t, baseFiles, cand, "web-1", "web-2")
	f := fileOf(imp, "inventory/prod.ini")
	if f == nil || f.Class != ClassInventory || f.Reach != ReachImplicit {
		t.Fatalf("inventory = %+v", f)
	}
	if f.Keys == nil || !slices.Equal(f.Keys.Added, []string{"web-2"}) || !slices.Equal(f.Keys.Changed, []string{"web-1"}) || len(f.Keys.Removed) != 0 {
		t.Errorf("hosts = %+v", f.Keys)
	}
	if f.Keys.Hidden != 2 {
		t.Errorf("hidden hosts = %d, want 2 (one added, one removed)", f.Keys.Hidden)
	}
	raw, _ := json.Marshal(imp)
	for _, bad := range []string{"secret-host", "hidden-1", "10.0.0.2"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("the comparison shows %q", bad)
		}
	}
}
