package tui

import (
	"fmt"
	"os"
	"testing"

	"github.com/vieitesss/recado/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanup, err := testenv.GuardClipboard()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tui test guard:", err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}
