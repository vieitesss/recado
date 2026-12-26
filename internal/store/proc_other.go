//go:build !linux && !darwin

package store

import "time"

// There is no reader of a process start for this OS, so the PID check alone
// decides whether an agent's process is still there.

func ProcessStartID(int) string { return "" }

func pidNamespace() string { return "" }

func processStartTime(int) (time.Time, bool) { return time.Time{}, false }

func processZombie(int) bool { return false }
