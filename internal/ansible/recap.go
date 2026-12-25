package ansible

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Counts is one host's line in Ansible's end-of-run summary, the PLAY RECAP
// block.
type Counts struct {
	OK          int `json:"ok"`
	Changed     int `json:"changed"`
	Unreachable int `json:"unreachable"`
	Failed      int `json:"failed"`
	Skipped     int `json:"skipped"`
	Rescued     int `json:"rescued"`
	Ignored     int `json:"ignored"`
}

// recapLine matches a summary line as the default callback prints it with
// colour off: the host name padded to 26 characters, or followed by one
// space when it is longer, then each count padded to four.
var recapLine = regexp.MustCompile(`^(\S+)\s+: ok=(\d+)\s+changed=(\d+)\s+unreachable=(\d+)\s+failed=(\d+)\s+skipped=(\d+)\s+rescued=(\d+)\s+ignored=(\d+)\s*$`)

// colourCode is an ANSI colour sequence. mangest switches colour off, so
// none should appear; dropping them keeps the summary readable if one does.
var colourCode = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Recap reads Ansible's end-of-run summary from its output, one line at a
// time, as the output arrives. It also notes the host patterns Ansible
// warned matched no host.
type Recap struct {
	found     bool
	inBlock   bool
	hosts     map[string]Counts
	unmatched []string
}

// unmatchedWarning starts the warning Ansible prints, once per pattern, for
// a play's hosts pattern that matches no host or group in the inventory.
// It names the pattern after any templating, and also for plays brought in
// by import_playbook, which a scan of the playbook file does not see.
const unmatchedWarning = "[WARNING]: Could not match supplied host pattern, ignoring: "

// Line takes one complete output line, without its line ending. Pass only
// lines that ended: a line cut off mid-way could hold a count cut short.
func (r *Recap) Line(line string) {
	line = colourCode.ReplaceAllString(strings.TrimSuffix(line, "\r"), "")
	if p, ok := strings.CutPrefix(line, unmatchedWarning); ok {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(r.unmatched, p) {
			r.unmatched = append(r.unmatched, p)
		}
		return
	}
	if strings.HasPrefix(line, "PLAY RECAP") {
		// Ansible prints one summary at the end. A later one replaces an
		// earlier, so only the end of the output counts.
		r.found, r.inBlock, r.hosts = true, true, map[string]Counts{}
		return
	}
	if !r.inBlock {
		return
	}
	if strings.TrimSpace(line) == "" {
		// The block ends at the first blank line. A line that is not a
		// summary line, such as a warning, is passed over.
		r.inBlock = false
		return
	}
	m := recapLine.FindStringSubmatch(line)
	if m == nil {
		return
	}
	n := make([]int, 7)
	for i := range n {
		v, err := strconv.Atoi(m[i+2])
		if err != nil {
			// Too many digits for an int: not a line Ansible printed.
			return
		}
		n[i] = v
	}
	r.hosts[m[1]] = Counts{OK: n[0], Changed: n[1], Unreachable: n[2], Failed: n[3],
		Skipped: n[4], Rescued: n[5], Ignored: n[6]}
}

// Hosts returns the counts of each host in the summary, and whether the
// output had a summary at all. A summary can be empty: a playbook whose
// hosts matched no server prints one with no lines. Without one,
// Ansible stopped before the end, for example on an unknown module.
func (r *Recap) Hosts() (map[string]Counts, bool) {
	out := make(map[string]Counts, len(r.hosts))
	for h, c := range r.hosts {
		out[h] = c
	}
	return out, r.found
}

// Ended reports whether the output's last summary is whole: the blank line
// Ansible prints after it has come.
func (r *Recap) Ended() bool { return r.found && !r.inBlock }

// Unmatched returns the host patterns Ansible warned matched no host, in
// the order it first warned of each.
func (r *Recap) Unmatched() []string {
	return slices.Clone(r.unmatched)
}

// ParseRecap reads the summary from a whole output. A last line with no
// line ending was cut off, and is not read.
func ParseRecap(output string) (map[string]Counts, bool) {
	var r Recap
	for {
		line, rest, ok := strings.Cut(output, "\n")
		if !ok {
			break
		}
		r.Line(line)
		output = rest
	}
	return r.Hosts()
}
