//go:build !linux && !darwin

package lifecycle

import "errors"

// There is no way here to identify a process for certain, so nothing is stopped.

func ProcessUID(int) (int, bool) { return 0, false }

func ProcessArgs(int) ([]string, bool) { return nil, false }

func ProcessEnv(int) ([]string, bool) { return nil, false }

func ProcessPIDs() ([]int, error) { return nil, nil }

func threadsStopped(int) (bool, error) { return false, nil }

func HoldsLock(int, string) bool { return false }

func HoldsAnyLock(int, []string) (bool, error) { return false, nil }

func lockOpeners(string) ([]int, error) {
	return nil, errors.New("not supported on this system")
}
