package runs

import (
	"strings"
	"testing"

	"mangest/internal/sandbox"
)

// Exercise both systemd units and Ansible's actual limit and credential path.
// The assert action runs on the controller; neither synthetic host is contacted.
func TestIsolationFollowedSSHInventory(t *testing.T) {
	if !isoStrict() {
		t.Skip("requires the disposable systemd runner fixture")
	}
	data, manager := isoSystemd(t)
	s := isoService(t, data, sandbox.ModeRequired, manager)
	r := Request{RepositoryID: 1, Playbook: "ping.yml", Commit: strings.Repeat("a", 40), TimeoutSeconds: 60}
	setFileFixture(t, s, &r, fileHostsYML+"    web-2:\n      ansible_host: second.invalid\n")
	r.Source.(unitFiles)[r.Playbook] = `- hosts: all
  gather_facts: false
  tasks:
    - name: Check the selected host and synthetic identity
      ansible.builtin.assert:
        that:
          - ansible_play_hosts_all == ['web-1']
          - ansible_user == 'fixture'
          - lookup('ansible.builtin.file', ansible_ssh_private_key_file) == '` + fileKeyBody + `'
      no_log: true
`
	run, err := s.Start(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	result := isoWait(t, s, run.ID)
	if result.Status != StatusSucceeded || strings.Contains(isoOutput(s, run.ID), fileKeyBody) {
		t.Fatalf("followed inventory: %s, %s", result.Status, result.Message)
	}
	if e := isoExecution(t, s, run.ID); e.Inventory != "followed_file" || e.Isolation.Sandbox != "systemd" {
		t.Fatal("missing isolated inventory evidence")
	}
}
