//go:build darwin

package store

import "golang.org/x/sys/unix"

const zombieState = 5

func isZombie(pid int) bool {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && proc.Proc.P_stat == zombieState
}
