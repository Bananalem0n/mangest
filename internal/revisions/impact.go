package revisions

// The comparison a reviewer sees between the approved revision (baseline)
// and the one asked for (candidate), stage S3 of docs/api-execution.md
// (8.1). It compares the two snapshots' files by internal fingerprints, says
// what kind of file each change is, and how the task's playbook reaches it,
// as far as mangest can trace without running Ansible. It is information
// for a person: no label or trace ever changes what approval needs, and
// nothing here grants a run (owner ruling 4C).
//
// Nothing it returns holds a file's content, a variable's value, a
// fingerprint, or a link's target: only paths, key names and words.

// How a path changed.
const (
	ChangeAdded    = "added"
	ChangeRemoved  = "removed"
	ChangeModified = "modified"
)

// What kind of file a path is: a guess from its place and name.
const (
	ClassCode          = "code"
	ClassVariables     = "variables"
	ClassConfig        = "config"
	ClassInventory     = "inventory"
	ClassTaskFile      = "task_file"
	ClassDocumentation = "documentation"
	ClassOther         = "other"
)

// How the task's playbook reaches a path. NotTraced never means unused:
// Ansible may still read it through a variable, a lookup or a plugin.
const (
	ReachPlaybook  = "playbook"
	ReachTraced    = "traced"
	ReachImplicit  = "implicit"
	ReachNotTraced = "not_traced"
)

// Labels: guesses from paths, shown to a reviewer, never acted on.
const (
	LabelNoFileChanges     = "no_file_changes"
	LabelDocumentationOnly = "documentation_only"
	LabelVariablesOnly     = "variables_only"
	LabelPlaybookChanged   = "playbook_changed"
	LabelConfigChanged     = "config_changed"
)

// Bounds on what a comparison reads, so a huge repository cannot make a
// review take forever. Past them the comparison says so, as unknown.
const (
	maxCompareEntries = 50000
	maxParsedFiles    = 5000
	maxParsedSize     = 1 << 20
	maxDependencies   = 200
)

// CompareInput names the two snapshot folders and what the comparison
// needs to know about the task. Base is "" when there is no baseline.
type CompareInput struct {
	Base, Candidate        string
	BasePlaybook, Playbook string
	// Inventories are the followed inventory files in this repository the
	// servers come from, in either revision.
	Inventories []string
	// VisibleHosts are the host names the viewer may see; an inventory
	// file's other hosts are only counted.
	VisibleHosts map[string]bool
}

// KeyChanges are the key names that changed in a variables file, the
// settings of ansible.cfg, or the hosts of an inventory file. Never a value.
type KeyChanges struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
	// Hidden counts the hosts that changed which the viewer may not see.
	Hidden int `json:"hidden,omitempty"`
}

// FileChange is one path that differs between the two revisions.
type FileChange struct {
	Path      string      `json:"path"`
	Change    string      `json:"change"`
	Class     string      `json:"class"`
	Reach     string      `json:"reach"`
	Keys      *KeyChanges `json:"keys,omitempty"`
	Encrypted bool        `json:"encrypted,omitempty"`
	Link      bool        `json:"link,omitempty"`
}

// Unknown is what mangest could not compare, and why.
type Unknown struct {
	What string `json:"what"`
	Why  string `json:"why"`
}

// Dependencies are the candidate's files the playbook was traced to.
type Dependencies struct {
	Complete bool     `json:"complete"`
	Files    []string `json:"files"`
	More     int      `json:"more"`
	Notes    []string `json:"notes"`
}

// Impact is a comparison. Compared is false when there is no baseline.
type Impact struct {
	Compared     bool         `json:"compared"`
	Files        []FileChange `json:"files"`
	Labels       []string     `json:"labels"`
	Unknown      []Unknown    `json:"unknown"`
	Dependencies Dependencies `json:"dependencies"`
}

const (
	whyEncrypted   = "encrypted with ansible-vault: mangest can tell it changed, not what changed"
	whyUnreadable  = "mangest could not read its keys"
	whyOutsideLink = "a link that leads outside the repository: what it points to is not part of the revision"
	whyTooMany     = "the repository has too many files for mangest to compare"
)
