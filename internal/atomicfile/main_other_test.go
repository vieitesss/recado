//go:build !linux

package atomicfile_test

import (
	"os"
	"testing"

	"github.com/vieitesss/recado/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }
