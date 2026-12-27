package launch_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/store"
)

func runRecadoCommand(t *testing.T, f *fixture, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Dir = f.repoDir
	cmd.Env = f.buildEnv()
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("run recado %v: %v", args, err)
		}
	}
	return outBuf.String(), errBuf.String(), code
}

func TestCallerResolutionAgreesWithTheCLI(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		want  string
	}{
		{
			name: "launcher address",
			setup: func(_ *testing.T, f *fixture) {
				f.setEnv("RECADO_ADDR", "manager")
			},
			want: "recado://local/manager",
		},
		{
			name: "nested codex session",
			setup: func(t *testing.T, f *fixture) {
				f.setEnv("RECADO_ADDR", "outer")
				f.setEnv("CODEX_THREAD_ID", "01a22336-0000-7000-8000-969a76713fa4")
				st := fixtureRecadoStore(t, f)
				if err := st.Register(store.Agent{ID: "76713fa4"}); err != nil {
					t.Fatalf("register agent: %v", err)
				}
			},
			want: "recado://local/76713fa4",
		},
		{
			name: "agy native session",
			setup: func(_ *testing.T, f *fixture) {
				f.setEnv("RECADO_HARNESS", "agy")
				f.setEnv("ANTIGRAVITY_CONVERSATION_ID", "1208f8ee-309e-4f0b-bf0c-6a0aa1262060")
			},
			want: "recado://local/1208f8ee",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(t, f)
			cliOut, cliErr, cliCode := runRecadoCommand(t, f, "whoami")
			if cliCode != 0 {
				t.Fatalf("whoami exit = %d, stderr:\n%s", cliCode, cliErr)
			}
			cliCaller := strings.TrimSpace(cliOut)
			if cliCaller != tc.want {
				t.Fatalf("whoami = %q, want %q", cliCaller, tc.want)
			}

			_, stderr, code := f.runWithStdin("Build.\n", "launch", "--host", "local", "--stage", "build", "--item", "caller-parity")
			if code != 0 {
				t.Fatalf("launch exit = %d, stderr:\n%s", code, stderr)
			}
			if got := f.onlyRecord().Caller; got != cliCaller {
				t.Fatalf("launch caller = %q, whoami said %q", got, cliCaller)
			}
		})
	}
}
