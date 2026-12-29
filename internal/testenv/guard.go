package testenv

import (
	"fmt"
	"os"
	"testing"
)

// Run is the whole TestMain of a package that needs no other setup: it runs
// the tests under Guard and returns the exit code.
func Run(m *testing.M) int {
	cleanup, err := Guard()
	if err != nil {
		fmt.Fprintln(os.Stderr, "test guard:", err)
		return 1
	}
	defer cleanup()
	return m.Run()
}

// Guard keeps the tests of a package away from the owner's real setup.
func Guard() (func(), error) {
	return GuardClipboard()
}
