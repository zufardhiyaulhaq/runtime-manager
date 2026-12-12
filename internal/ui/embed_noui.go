//go:build !ui

package ui

import "io/fs"

// distFS has no files in a build without the ui tag.
func distFS() (fs.FS, bool) { return nil, false }
