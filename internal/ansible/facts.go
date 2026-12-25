package ansible

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// SetupArgs asks Ansible's setup module for the allow-listed facts only
// (docs/api-slice-8.md, "Server facts"). The subsets leave out the
// environment, users and network; the filter narrows the answer to the keys
// SetupFacts reads.
const SetupArgs = "gather_subset=!all,!min,hardware,virtual,distribution,pkg_mgr,python,date_time,platform " +
	"filter=ansible_distribution,ansible_distribution_version,ansible_os_family,ansible_kernel," +
	"ansible_architecture,ansible_processor_vcpus,ansible_memtotal_mb,ansible_mounts," +
	"ansible_uptime_seconds,ansible_python_version,ansible_pkg_mgr,ansible_virtualization_type,ansible_date_time"

// SetupFacts are the facts mangest keeps of what setup returns. Nothing
// else is read, so a setup that sends more, ansible_env above all, does not
// get it past this package. A missing text is "", a missing number nil.
type SetupFacts struct {
	Distribution        string
	DistributionVersion string
	OSFamily            string
	Kernel              string
	Architecture        string
	VCPUs               *int64
	MemTotalMB          *int64
	UptimeSeconds       *int64
	// Root is the "/" entry of ansible_mounts, or nil when there is none.
	Root           *Mount
	PythonVersion  string
	PkgMgr         string
	Virtualization string
	TZ             string
	TZOffset       string
}

// Mount is the size of a file system, without its device or options.
type Mount struct {
	SizeTotal     *int64
	SizeAvailable *int64
}

// rawFacts names each allow-listed key. Each value is decoded on its own, so
// one in an unexpected shape loses that fact and not the others.
type rawFacts struct {
	Distribution        json.RawMessage `json:"ansible_distribution"`
	DistributionVersion json.RawMessage `json:"ansible_distribution_version"`
	OSFamily            json.RawMessage `json:"ansible_os_family"`
	Kernel              json.RawMessage `json:"ansible_kernel"`
	Architecture        json.RawMessage `json:"ansible_architecture"`
	VCPUs               json.RawMessage `json:"ansible_processor_vcpus"`
	MemTotalMB          json.RawMessage `json:"ansible_memtotal_mb"`
	Mounts              json.RawMessage `json:"ansible_mounts"`
	UptimeSeconds       json.RawMessage `json:"ansible_uptime_seconds"`
	PythonVersion       json.RawMessage `json:"ansible_python_version"`
	PkgMgr              json.RawMessage `json:"ansible_pkg_mgr"`
	Virtualization      json.RawMessage `json:"ansible_virtualization_type"`
	DateTime            json.RawMessage `json:"ansible_date_time"`
}

type rawMount struct {
	Mount         json.RawMessage `json:"mount"`
	SizeTotal     json.RawMessage `json:"size_total"`
	SizeAvailable json.RawMessage `json:"size_available"`
}

type rawDateTime struct {
	TZ       json.RawMessage `json:"tz"`
	TZOffset json.RawMessage `json:"tz_offset"`
}

// parseSetupFacts reads the allow-list from a result's ansible_facts, or
// returns nil when there is no such object.
func parseSetupFacts(raw json.RawMessage) *SetupFacts {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var r rawFacts
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil
	}
	f := &SetupFacts{
		Distribution:        factText(r.Distribution),
		DistributionVersion: factText(r.DistributionVersion),
		OSFamily:            factText(r.OSFamily),
		Kernel:              factText(r.Kernel),
		Architecture:        factText(r.Architecture),
		VCPUs:               factCount(r.VCPUs),
		MemTotalMB:          factCount(r.MemTotalMB),
		UptimeSeconds:       factCount(r.UptimeSeconds),
		PythonVersion:       factText(r.PythonVersion),
		PkgMgr:              factText(r.PkgMgr),
		Virtualization:      factText(r.Virtualization),
	}
	var mounts []rawMount
	if json.Unmarshal(r.Mounts, &mounts) == nil {
		for _, m := range mounts {
			if factText(m.Mount) == "/" {
				f.Root = &Mount{SizeTotal: factCount(m.SizeTotal), SizeAvailable: factCount(m.SizeAvailable)}
				break
			}
		}
	}
	var dt rawDateTime
	if json.Unmarshal(r.DateTime, &dt) == nil {
		f.TZ, f.TZOffset = factText(dt.TZ), factText(dt.TZOffset)
	}
	return f
}

// factText is a JSON string's value, or "" for anything else.
func factText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// factCount is a whole number from 0 up, given as a JSON number or as its
// text (a Mac's setup gives the CPU count as text), or nil.
func factCount(raw json.RawMessage) *int64 {
	text := strings.TrimSpace(string(raw))
	if s := factText(raw); s != "" {
		text = s
	}
	if text == "" || strings.Trim(text, "0123456789") != "" {
		return nil
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}
