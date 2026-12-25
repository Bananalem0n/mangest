//go:build !linux

package sandbox

import "errors"

func RunArtifacts() error { return errors.New("run-artifacts requires Linux") }

func Exec() error { return errors.New("run-exec requires Linux") }
