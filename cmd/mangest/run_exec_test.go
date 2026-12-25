package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunExecRejectsOutsideUnit(t *testing.T) {
	for _, args := range [][]string{{"run-exec"}, {"run-exec", "other"}, {"run-exec", "/work/spec.json"}} {
		var stderr bytes.Buffer
		if n := run(context.Background(), args, &bytes.Buffer{}, &stderr, nil); n == 0 || !strings.Contains(stderr.String(), "run-exec") {
			t.Fatalf("%v: %d %s", args, n, stderr.String())
		}
	}
	if !strings.Contains(runnerUnitTemplate, "StandardOutput=null") || !strings.Contains(runnerUnitTemplate, "StandardError=null") {
		t.Fatal("open FIFO only inside the unit namespace")
	}
}
