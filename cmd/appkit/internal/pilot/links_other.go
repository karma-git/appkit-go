//go:build !unix

package pilot

import "os"

// Non-Unix callers must ensure the checkout contains no hard-linked aliases.
func singleLink(os.FileInfo) bool { return true }
