//go:build !linux && !darwin

package relay

import "errors"

// There is no way here to identify a process for certain, so Replace stops none.

func processUID(int) (int, bool) { return 0, false }

func processArgs(int) ([]string, bool) { return nil, false }

func processEnv(int) ([]string, bool) { return nil, false }

func processPIDs() ([]int, error) { return nil, nil }

func threadsStopped(int) (bool, error) { return false, nil }

func holdsLock(int, string) bool { return false }

func holdsAnyLock(int, []string) (bool, error) { return false, nil }

func lockOpeners(string) ([]int, error) {
	return nil, errors.New("not supported on this system")
}
