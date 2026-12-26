//go:build !linux && !darwin

package store

import "time"

// processObservation is what one look at a process by the OS says about it.
// This OS does not say anything.
type processObservation struct{ zombie bool }

func observeProcess(int) processObservation { return processObservation{} }

func (processObservation) startID() string { return "" }

func (processObservation) startTime() (time.Time, bool) { return time.Time{}, false }

// There is no reader of a process start or state for this OS, so the PID check
// alone decides whether an agent's process is still there.

func ProcessStartID(pid int) string { return observeProcess(pid).startID() }

func pidNamespace() string { return "" }

func processStartTime(pid int) (time.Time, bool) { return observeProcess(pid).startTime() }

func processZombie(pid int) bool { return observeProcess(pid).zombie }
