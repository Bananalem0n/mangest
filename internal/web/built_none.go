//go:build !ui

package web

import "io/fs"

// Built returns nil: this binary was built without the tag ui, so it holds
// no page, and Handler answers the page's paths with how to build it.
func Built() fs.FS { return nil }
