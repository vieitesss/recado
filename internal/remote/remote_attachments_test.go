package remote_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/remote"
)

func TestDeliverCommandOnlyAddsAttachmentsWhenNeeded(t *testing.T) {
	cases := []struct {
		name        string
		attachments []envelope.Attachment
		wantArgs    string
		wantInput   []string
		denyInput   []string
	}{
		{
			name:      "no files",
			wantArgs:  "recado deliver --json",
			denyInput: []string{`"attachments"`},
		},
		{
			name:        "files",
			attachments: []envelope.Attachment{{Name: "notes.txt", Path: "/private/notes.txt", Data: []byte("abc")}},
			wantArgs:    "recado deliver --json --attachments",
			wantInput:   []string{`"attachments":[{"name":"notes.txt","data":"YWJj"}]`},
			denyInput:   []string{"/private/notes.txt", `"path"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			argsPath := filepath.Join(dir, "args")
			inputPath := filepath.Join(dir, "input")
			script := fmt.Sprintf(
				`printf '%%s' "$0 $*" > %q; cat > %q; printf '%%s' '{"delivered":[{"id":"01JB7Q4W2Z6ZC9M1Z3X4Y5V6T7","short":"v6t7","to":"recado://local/worker","pushed":true}]}'`,
				argsPath, inputPath,
			)
			r := fakeRegistry(t, script)
			env, from, to := deliverInput(t)
			env.Attachments = tc.attachments
			if _, err := (remote.Client{Machines: r}).Deliver(env, from, to); err != nil {
				t.Fatal(err)
			}
			args, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(args); got != tc.wantArgs {
				t.Errorf("command = %q, want %q", got, tc.wantArgs)
			}
			input, err := os.ReadFile(inputPath)
			if err != nil {
				t.Fatal(err)
			}
			line := strings.TrimSpace(string(input))
			for _, want := range tc.wantInput {
				if !strings.Contains(line, want) {
					t.Errorf("envelope %s missing %q", line, want)
				}
			}
			for _, deny := range tc.denyInput {
				if strings.Contains(line, deny) {
					t.Errorf("envelope %s must not contain %q", line, deny)
				}
			}
		})
	}
}

func TestOlderRecadoAttachmentsFailureSuggestsUpdate(t *testing.T) {
	cases := []struct {
		name        string
		script      string
		attachments []envelope.Attachment
		want        string
		isUsage     bool
	}{
		{
			name:        "old flag with attachments",
			script:      `printf 'unknown flag: --attachments\n' >&2; exit 2`,
			attachments: []envelope.Attachment{{Name: "a.txt", Data: []byte("a")}},
			want:        "update recado on rpi",
		},
		{
			name:    "old flag without attachments keeps today's message",
			script:  `printf 'unknown flag: --attachments\n' >&2; exit 2`,
			want:    `remote recado rejected input on machine "rpi": unknown flag: --attachments`,
			isUsage: true,
		},
		{
			name:        "other exit 2 keeps today's message",
			script:      `printf 'invalid input\n' >&2; exit 2`,
			attachments: []envelope.Attachment{{Name: "a.txt", Data: []byte("a")}},
			want:        `remote recado rejected input on machine "rpi": invalid input`,
			isUsage:     true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, from, to := deliverInput(t)
			env.Attachments = tc.attachments
			_, err := (remote.Client{Machines: fakeRegistry(t, tc.script)}).Deliver(env, from, to)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if errors.Is(err, remote.ErrRemoteUsage) != tc.isUsage {
				t.Fatalf("ErrRemoteUsage = %v, want %v", errors.Is(err, remote.ErrRemoteUsage), tc.isUsage)
			}
		})
	}
}
