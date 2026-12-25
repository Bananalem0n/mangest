//go:build !unix

package api

import "os/exec"

// killGroupOnCancel keeps exec's default where there are no process groups:
// only the program itself is killed.
func killGroupOnCancel(*exec.Cmd) {}
