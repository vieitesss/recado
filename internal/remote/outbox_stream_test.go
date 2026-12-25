package remote_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/remote"
)

func TestOutboxStreamRetriesWithoutAttachmentsWhenAnOlderRecadoRejectsTheFlag(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`printf '%%s\n' "$*" >> %q
case " $* " in *" --attachments "*)
	printf 'unknown flag: --attachments\n' >&2
	exit 2
esac
printf '{"offset":0,"caught_up":true}\n'
`, logPath)
	var stderr strings.Builder
	stream, err := (remote.Client{Machines: fakeRegistry(t, script)}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	out, readErr := io.ReadAll(stream.Stdout)
	stream.Close()
	if readErr != nil {
		t.Fatalf("read = %v", readErr)
	}
	if got, want := string(out), `{"offset":0,"caught_up":true}`+"\n"; got != want {
		t.Fatalf("stdout = %q, want fallback output %q", got, want)
	}
	if stderr.String() != "" {
		t.Fatalf("old flag rejection reached stderr: %q", stderr.String())
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "--attachments") || strings.Contains(lines[1], "--attachments") {
		t.Fatalf("calls = %q, want first with --attachments then without", lines)
	}

	if stderr.Len() != 0 {
		t.Fatalf("stderr after first pull = %q", stderr.String())
	}
}

func TestOutboxStreamRetriesTheFlagOnEveryNewPull(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`printf '%%s\n' "$*" >> %q
case " $* " in *" --attachments "*)
	printf 'unknown flag: --attachments\n' >&2
	exit 2
esac
printf '{"offset":0,"caught_up":true}\n'
`, logPath)
	client := remote.Client{Machines: fakeRegistry(t, script)}
	for i := range 2 {
		var stderr strings.Builder
		stream, err := client.OutboxStream(context.Background(), "rpi", []string{"host"}, 0, &stderr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(stream.Stdout); err != nil {
			t.Fatal(err)
		}
		stream.Close()
		if stderr.String() != "" {
			t.Fatalf("pull %d stderr = %q", i, stderr.String())
		}
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "--attachments") || strings.Contains(lines[1], "--attachments") ||
		!strings.Contains(lines[2], "--attachments") || strings.Contains(lines[3], "--attachments") {
		t.Fatalf("calls = %q, want the flag retried first on both pulls", lines)
	}
}

func TestOutboxStreamFallsBackWhenAnyStderrLineIsTheOldFlagRejection(t *testing.T) {
	cases := []struct {
		name   string
		stderr string
	}{
		{
			name:   "banner before",
			stderr: `Warning: Permanently added 'box.example' (ED25519) to the list of known hosts.\nrecado: unknown flag: --attachments\n`,
		},
		{
			name:   "line after",
			stderr: `unknown flag: --attachments\nconnection closed\n`,
		},
		{
			name:   "banner before and after",
			stderr: `Welcome to box\nrecado: unknown flag: --attachments\nssh: goodbye\n`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "calls")
			script := fmt.Sprintf(`printf '%%s\n' "$*" >> %q
case " $* " in *" --attachments "*)
	printf %q >&2
	exit 2
esac
printf '{"offset":0,"caught_up":true}\n'
`, logPath, tc.stderr)
			var stderr strings.Builder
			stream, err := (remote.Client{Machines: fakeRegistry(t, script)}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, &stderr)
			if err != nil {
				t.Fatal(err)
			}
			out, readErr := io.ReadAll(stream.Stdout)
			stream.Close()
			if readErr != nil {
				t.Fatalf("read = %v", readErr)
			}
			if got, want := string(out), `{"offset":0,"caught_up":true}`+"\n"; got != want {
				t.Fatalf("stdout = %q, want fallback output %q", got, want)
			}
			if stderr.String() != "" {
				t.Fatalf("rejected attempt reached stderr: %q", stderr.String())
			}
			calls, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
			if len(lines) != 2 || !strings.Contains(lines[0], "--attachments") || strings.Contains(lines[1], "--attachments") {
				t.Fatalf("calls = %q, want first with --attachments then without", lines)
			}
		})
	}
}

func TestOutboxStreamFallsBackOnlyOnExactOldFlagRejection(t *testing.T) {
	cases := []struct {
		name   string
		script string
	}{
		{
			name:   "another flag",
			script: `printf 'unknown flag: --other\n' >&2; exit 2`,
		},
		{
			name:   "different exit code",
			script: `printf 'unknown flag: --attachments\n' >&2; exit 1`,
		},
		{
			name:   "prefixed extra text",
			script: `printf 'bad: unknown flag: --attachments\n' >&2; exit 2`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "calls")
			script := fmt.Sprintf("printf '%%s\\n' \"$*\" >> %q\n%s\n", logPath, tc.script)
			var stderr strings.Builder
			stream, err := (remote.Client{Machines: fakeRegistry(t, script)}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, &stderr)
			if err != nil {
				t.Fatal(err)
			}
			out, readErr := io.ReadAll(stream.Stdout)
			stream.Close()
			if readErr != nil {
				t.Fatalf("read = %v", readErr)
			}
			if len(out) != 0 {
				t.Fatalf("stdout = %q, want none", out)
			}
			if stderr.String() == "" {
				t.Fatal("stderr = empty, want the rejection visible")
			}
			calls, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); len(lines) != 1 {
				t.Fatalf("calls = %q, want no fallback", lines)
			}
		})
	}
}

func TestOutboxStreamDoesNotFallBackAfterWritingStdout(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`printf '%%s\n' "$*" >> %q
case " $* " in *" --attachments "*)
	printf 'x'
	printf 'recado: unknown flag: --attachments\n' >&2
	exit 2
esac
printf 'fallback\n'
`, logPath)
	var stderr strings.Builder
	stream, err := (remote.Client{Machines: fakeRegistry(t, script)}).OutboxStream(context.Background(), "rpi", []string{"host"}, 0, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	out, readErr := io.ReadAll(stream.Stdout)
	stream.Close()
	if readErr != nil {
		t.Fatalf("read = %v", readErr)
	}
	if string(out) != "x" {
		t.Fatalf("stdout = %q, want only the first attempt's output", out)
	}
	if !strings.Contains(stderr.String(), "unknown flag: --attachments") {
		t.Fatalf("stderr = %q, want the rejection logged", stderr.String())
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); len(lines) != 1 {
		t.Fatalf("calls = %q, want no fallback after stdout", lines)
	}
}
