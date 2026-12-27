package remote_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
)

func fakeRegistry(t *testing.T, script string) *machine.Registry {
	t.Helper()
	r := &machine.Registry{Path: filepath.Join(t.TempDir(), "machines.toml"), Kinds: map[string]machine.Kind{
		"fake": func(string) []string { return []string{"sh", "-c", script} },
	}}
	if err := r.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFailuresClassifyTransportErrors(t *testing.T) {
	cases := []struct {
		name    string
		script  string
		want    string
		isUsage bool
	}{
		{
			name:   "missing recado",
			script: `printf 'recado: command not found\n' >&2; exit 127`,
			want:   `machine "rpi": recado is not installed or not on PATH: recado: command not found`,
		},
		{
			name:    "usage rejection",
			script:  `printf 'invalid input\n' >&2; exit 2`,
			want:    `remote recado rejected input on machine "rpi": invalid input`,
			isUsage: true,
		},
		{
			name:   "transport failure",
			script: `printf 'connection-refused\n' >&2; exit 255`,
			want:   `machine "rpi" transport failed: exit status 255: connection-refused`,
		},
		{
			name:   "transport failure without stderr",
			script: `exit 255`,
			want:   `machine "rpi" transport failed: exit status 255`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := remote.Client{Machines: fakeRegistry(t, tc.script)}.Agents(context.Background(), "rpi", false, &struct{}{})
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if errors.Is(err, remote.ErrRemoteUsage) != tc.isUsage {
				t.Fatalf("ErrRemoteUsage = %v, want %v", errors.Is(err, remote.ErrRemoteUsage), tc.isUsage)
			}
		})
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestAgentsIgnoresWarningsThatCannotBeWritten(t *testing.T) {
	client := remote.Client{
		Machines: fakeRegistry(t, `printf 'warning: damaged entry\n' >&2; printf '{"agents":[]}'`),
		Stderr:   brokenWriter{},
	}
	var got struct {
		Agents []struct{} `json:"agents"`
	}
	if err := client.Agents(context.Background(), "rpi", false, &got); err != nil {
		t.Fatalf("Agents = %v, want success despite an unwritable warning", err)
	}
}

func TestAgentsAcceptsWaitDelayAfterSuccessfulExit(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 0 {
			return
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
	script := fmt.Sprintf(`sleep 30 &
printf '%%s\n' "$!" > %q
printf '%%s\n' '{"agents":[{"id":"subagent-build-one","state":"busy"}]}'
exit 0
`, pidFile)
	var got struct {
		Agents []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"agents"`
	}
	start := time.Now()
	if err := (remote.Client{Machines: fakeRegistry(t, script)}).Agents(context.Background(), "rpi", false, &got); err != nil {
		t.Fatalf("Agents = %v, want success despite the background child", err)
	}
	elapsed := time.Since(start)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("Agents took %s, want at least the 200ms WaitDelay", elapsed)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("Agents took %s, want it to stop waiting near the 200ms WaitDelay", elapsed)
	}
	if len(got.Agents) != 1 || got.Agents[0].ID != "subagent-build-one" || got.Agents[0].State != "busy" {
		t.Fatalf("Agents decoded = %+v", got.Agents)
	}
}

func TestAgentsCancelsPromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := (remote.Client{Machines: fakeRegistry(t, `while :; do sleep 0.05; done`)}).Agents(ctx, "rpi", false, &struct{}{})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("Agents = nil, want a cancellation error")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Agents took %s to stop after cancellation", elapsed)
	}
}

func TestAgentsAsksForGoneAgentsOnlyWhenTold(t *testing.T) {
	// The transport answers with the command it was asked to run.
	client := remote.Client{Machines: fakeRegistry(t, `printf '{"command":"%s %s"}' "$0" "$*"`)}
	for withGone, want := range map[bool]string{
		false: "recado agents --json",
		true:  "recado agents --json --all",
	} {
		var got struct {
			Command string `json:"command"`
		}
		if err := client.Agents(context.Background(), "rpi", withGone, &got); err != nil {
			t.Fatal(err)
		}
		if got.Command != want {
			t.Errorf("withGone=%v ran %q, want %q", withGone, got.Command, want)
		}
	}
}

func deliverInput(t *testing.T) (envelope.Envelope, addr.Address, addr.Address) {
	t.Helper()
	from, err := addr.Parse("recado://local/manager")
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado://rpi/worker")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(from, to, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.ID = "01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7"
	return env, from, to
}

func TestDeliverAcceptsOnlyItsOwnLocalDelivery(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    string
	}{
		{
			name:    "accepted",
			payload: `{"delivered":[{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","short":"v6t7","to":"recado://local/worker","pushed":true}]}`,
		},
		{
			name:    "empty",
			payload: `{"delivered":[]}`,
			want:    `machine "rpi": invalid deliver response`,
		},
		{
			name:    "two results",
			payload: `{"delivered":[{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","short":"v6t7","to":"recado://local/worker"},{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","short":"v6t7","to":"recado://local/worker"}]}`,
			want:    `machine "rpi": invalid deliver response`,
		},
		{
			name:    "empty short id",
			payload: `{"delivered":[{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","short":"","to":"recado://local/worker"}]}`,
			want:    `machine "rpi": invalid deliver response`,
		},
		{
			name:    "other id",
			payload: `{"delivered":[{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T8","short":"v6t8","to":"recado://local/worker"}]}`,
			want:    `machine "rpi": invalid deliver response`,
		},
		{
			name:    "not local",
			payload: `{"delivered":[{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","short":"v6t7","to":"recado://rpi/worker"}]}`,
			want:    `machine "rpi": invalid deliver response`,
		},
		{
			name:    "bad JSON",
			payload: `not json`,
			want:    `machine "rpi": invalid deliver response: `,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, from, to := deliverInput(t)
			r := fakeRegistry(t, "printf '%s' '"+tc.payload+"'")
			got, err := remote.Client{Machines: r}.Deliver(env, from, to)
			if tc.want != "" {
				if err == nil {
					t.Fatalf("Deliver succeeded with %+v, want %q", got, tc.want)
				}
				if tc.name == "bad JSON" {
					if !strings.HasPrefix(err.Error(), tc.want) {
						t.Fatalf("error = %q, want prefix %q", err, tc.want)
					}
				} else if err.Error() != tc.want {
					t.Fatalf("error = %q, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Short != "v6t7" || !got.Pushed {
				t.Fatalf("delivery = %+v, want short v6t7 pushed", got)
			}
		})
	}
}
