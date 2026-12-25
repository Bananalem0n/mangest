//go:build !unix

package repos

import "os/exec"

// startAlone keeps exec's default where there are no sessions or process
// groups: only git itself is killed when the context ends.
func startAlone(*exec.Cmd) {}
