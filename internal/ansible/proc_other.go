//go:build !unix

package ansible

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// startAlone keeps exec's default where there are no sessions or process
// groups: only Ansible itself is killed when the context ends.
func startAlone(*exec.Cmd) {}

// hold leaves cmd as it is: mangest reads no process table here (see
// Identity), so there is nothing to note before Ansible runs.
func hold(*exec.Cmd) (release, ready *os.File, given []*os.File, err error) {
	return nil, nil, nil, nil
}

// waitReady is never called here: hold gives no ready pipe.
func waitReady(*os.File) {}

// waitExited returns at once: Stop here kills through the process's
// handle, which stays Ansible's until it is released.
func waitExited(int) {}

// Stop kills ansible-playbook, where there is no polite signal to send, and
// returns once it has exited, which Wait sees. It reports false, and does
// nothing, when Ansible had already exited.
func (p *Playbook) Stop(time.Duration) (bool, error) {
	select {
	case <-p.exited:
		return false, nil
	default:
	}
	err := p.cmd.Process.Kill()
	<-p.exited
	if err != nil {
		return true, fmt.Errorf("stop ansible-playbook: %w", err)
	}
	return true, nil
}

// Identity returns errors.ErrUnsupported: mangest reads no process table
// here, so it notes nothing for StopLeft.
func (p *Playbook) Identity() (Identity, error) { return Identity{}, errors.ErrUnsupported }

// Running returns id: nothing is read here.
func (p *Playbook) Running(id Identity) Identity { return id }

// ReadIdentity returns errors.ErrUnsupported, as Identity does.
func ReadIdentity(int) (Identity, error) { return Identity{}, errors.ErrUnsupported }

// StopLeft returns errors.ErrUnsupported, as Identity gives it nothing.
func StopLeft(id Identity, _ time.Duration) (Identity, bool, error) {
	return id, false, errors.ErrUnsupported
}
