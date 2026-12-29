package atomicfile_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/testenv"
)

const (
	seccompModeEnv = "RECADO_ATOMICFILE_SECCOMP_MODE"
	seccompPathEnv = "RECADO_ATOMICFILE_SECCOMP_PATH"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(seccompModeEnv); mode != "" {
		runSeccompHelper(mode)
		return
	}
	os.Exit(testenv.Run(m))
}

// runSeccompHelper makes one sync or close fail and writes a file, reporting
// whether atomicfile.Write returned that failure.
func runSeccompHelper(mode string) {
	path := os.Getenv(seccompPathEnv)
	var syscallNo, errno uint32
	switch mode {
	case "sync":
		syscallNo, errno = uint32(unix.SYS_FSYNC), uint32(unix.EOPNOTSUPP)
	case "close":
		syscallNo, errno = uint32(unix.SYS_CLOSE), uint32(unix.EIO)
	default:
		fmt.Printf("RESULT false unknown mode %q\n", mode)
		os.Exit(0)
	}
	const (
		bpfLDW   = 0x20 // BPF_LD | BPF_W | BPF_ABS
		bpfJEQ   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
		bpfRET   = 0x06 // BPF_RET | BPF_K
		nrOffset = 0    // offsetof(struct seccomp_data, nr)
	)
	filter := []unix.SockFilter{
		{Code: bpfLDW, K: nrOffset},
		{Code: bpfJEQ, Jf: 1, K: syscallNo},
		{Code: bpfRET, K: unix.SECCOMP_RET_ERRNO | errno},
		{Code: bpfRET, K: unix.SECCOMP_RET_ALLOW},
	}
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		fmt.Printf("RESULT false prctl no_new_privs: %v\n", err)
		os.Exit(0)
	}
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0); err != nil {
		fmt.Printf("RESULT false prctl seccomp: %v\n", err)
		os.Exit(0)
	}
	err := atomicfile.Write(path, []byte("new"), 0o600)
	want := error(unix.Errno(errno))
	ok := err != nil && errors.Is(err, want)
	fmt.Printf("RESULT %t err=%v want=%v\n", ok, err, want)
	os.Exit(0)
}

// A sync or close failure must fail Write and leave the old file and no
// temporary file. Seccomp injects those failures in a helper process so the
// test needs no seam in the package and does not alter this process.
func TestWriteReportsSyncAndCloseFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
	}{
		{name: "sync", mode: "sync"},
		{name: "close", mode: "close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, path := withFile(t)
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), seccompModeEnv+"="+tc.mode, seccompPathEnv+"="+path)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helper: %v: %s", err, out)
			}
			line := strings.TrimSpace(string(out))
			if !strings.HasPrefix(line, "RESULT true ") {
				t.Fatalf("atomicfile.Write did not report the %s failure: %s", tc.mode, line)
			}
			wantContent(t, path, "old")
			if got := names(t, dir); len(got) != 1 || got[0] != "f" {
				t.Errorf("files after the failed write = %q, want only f", got)
			}
		})
	}
}
