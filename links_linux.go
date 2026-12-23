package main

import (
	"fmt"
	"os"
)

// openedPath tells where an open file really is.
func openedPath(f *os.File) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
}
