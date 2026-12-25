//go:build !unix

package sandbox

import "context"

func DetectSystemd(context.Context, string, string, string) (Capability, *Systemd) {
	return Detect(), nil
}
