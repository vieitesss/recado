//go:build !linux

package lifecycle

import (
	"os"
	"testing"

	"github.com/vieitesss/recado/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }
