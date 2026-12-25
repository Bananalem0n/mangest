package ansible

import (
	"errors"
	"slices"
)

// Identity is what tells a run's ansible-playbook process from any other
// process, now or after mangest has restarted, and what StopLeft has
// learned so far of the processes Ansible started. A pid alone would not
// do, as a pid is given to a new process once the old one is gone.
//
// The start time is exact: to the microsecond on macOS, which also gives
// each process an id no other gets until the system starts again, and in
// clock ticks since the system started on Linux. Neither moves when the
// system's clock is changed. Both count from the system's start, which
// Boot names, so an Identity names nothing once the system has started
// again.
type Identity struct {
	Pid     int    `json:"pid"`
	Pgid    int    `json:"pgid"`
	Started string `json:"started"`
	// Program is the name of the program the process ran when it was last
	// read: the shell that holds Ansible, and then Ansible's own (Running).
	// It is kept to tell a reader of the file what the process was, and
	// never to tell the process from another: it changes each time the
	// process runs a new program.
	Program string `json:"program"`
	// ID is the unique id macOS gives the process, 0 elsewhere.
	ID uint64 `json:"unique_id,omitempty"`
	// Boot names the system's start the process started after.
	Boot string `json:"boot"`
	// Versions are the versions macOS gave the process, once when it
	// started and again when it began to run Ansible, and those of every
	// process StopLeft found of Ansible's. The process each of them
	// starts keeps its version for good, so it is found by them.
	Versions []uint32 `json:"versions,omitempty"`
	// IDs are the unique ids of the processes StopLeft found of Ansible's,
	// ended ones included, on macOS. A process keeps the unique id of the
	// one that started it after that one has exited, so it is found by
	// them too.
	IDs []uint64 `json:"unique_ids,omitempty"`
	// Found is what StopLeft found of Ansible's that was still running
	// when it gave up. A later StopLeft starts from it as well, so such a
	// process is still found once the one that started it has exited.
	Found []Process `json:"found,omitempty"`
}

// Process identifies one process of Ansible's that StopLeft found, the
// same way Identity identifies Ansible.
type Process struct {
	Pid     int    `json:"pid"`
	Pgid    int    `json:"pgid"`
	Started string `json:"started"`
	// Program is as Identity's; a process may run under no name, so it
	// may be empty.
	Program string `json:"program,omitempty"`
	ID      uint64 `json:"unique_id,omitempty"`
}

// ErrExited means ansible-playbook had already exited, so it has no
// identity to read.
var ErrExited = errors.New("ansible-playbook has already exited")

// check reports a record mangest would not have written.
func (id Identity) check() error {
	if id.Pid <= 1 || id.Pgid <= 1 || id.Started == "" || id.Program == "" || id.Boot == "" {
		return errors.New("the record does not name a process")
	}
	for _, f := range id.Found {
		if f.Pid <= 1 || f.Started == "" {
			return errors.New("the record names a process it does not identify")
		}
	}
	return nil
}

// withVersion returns id with v among its versions.
func (id Identity) withVersion(v uint32) Identity {
	if v != 0 && !slices.Contains(id.Versions, v) {
		id.Versions = append(slices.Clip(id.Versions), v)
	}
	return id
}
