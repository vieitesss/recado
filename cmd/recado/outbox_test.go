package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
)

func TestOutboxAfterAndHost(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
	mustExec(t, a, "", "send", "recado+upstream://other/two", "other")
	mustExec(t, a, "", "send", "recado+upstream://host/one", "last")
	out := mustExec(t, a, "", "outbox", "--host", "host", "--json")
	dec := json.NewDecoder(strings.NewReader(out))
	var first, last struct {
		Offset   int64             `json:"offset"`
		Envelope envelope.Envelope `json:"envelope"`
	}
	if err := dec.Decode(&first); err != nil {
		t.Fatal(err)
	}
	if err := dec.Decode(&last); err != nil {
		t.Fatal(err)
	}
	if first.Envelope.Body != "first" || last.Envelope.Body != "last" || first.Offset <= 0 || last.Offset <= first.Offset {
		t.Fatalf("records = %+v %+v", first, last)
	}
	after := mustExec(t, a, "", "outbox", "--host", "host", "--after", strconv.FormatInt(first.Offset, 10), "--json")
	if strings.Contains(after, "first") || strings.Contains(after, `"body":"other"`) || !strings.Contains(after, `"others":{"other":1}`) || !strings.Contains(after, "last") {
		t.Fatalf("after = %s", after)
	}
}

func TestOutboxInvalidOffsetsAndIOFailures(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")
	if _, err := exec(t, a, "", "outbox", "--host", "host", "--after", "1"); exitCode(err) != 2 {
		t.Errorf("offset beyond missing outbox: exit %d, want 2 (err %v)", exitCode(err), err)
	}
	mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
	for _, offset := range []string{"-1", "1", "999999"} {
		if _, err := exec(t, a, "", "outbox", "--host", "host", "--after", offset); exitCode(err) != 2 {
			t.Errorf("offset %s: exit %d, want 2 (err %v)", offset, exitCode(err), err)
		}
	}
	path := filepath.Join(a.Root, "outbox.jsonl")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := exec(t, a, "", "outbox", "--host", "host"); exitCode(err) != 1 {
		t.Errorf("outbox read failure: exit %d, want 1 (err %v)", exitCode(err), err)
	}
}

// followFrames runs outbox --follow --json until it has written count lines.
func followFrames(t *testing.T, a *app, after int64, count int) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	cmd := newRootCmd(a)
	cmd.SetArgs([]string{"outbox", "--follow", "--host", "host", "--json", "--after", strconv.FormatInt(after, 10)})
	cmd.SetOut(w)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.CloseWithError(cmd.ExecuteContext(ctx))
	}()
	defer func() {
		cancel()
		r.Close()
		<-done
	}()
	s := bufio.NewScanner(r)
	var lines []string
	for len(lines) < count && s.Scan() {
		lines = append(lines, s.Text())
	}
	if len(lines) != count {
		t.Fatalf("follow wrote %d lines %q, want %d (err %v)", len(lines), lines, count, s.Err())
	}
	return lines
}

func firstOutboxID(t *testing.T, a *app) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(a.Root, "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	env, err := envelope.Decode([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return env.ID
}

func TestOutboxFollowPutsTheOutboxIDOnEveryFrame(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	// The first record is for another host: it still names the outbox.
	mustExec(t, a, "", "send", "recado+upstream://other/two", "other")
	mustExec(t, a, "", "send", "recado+upstream://host/one", "wanted")
	id := firstOutboxID(t, a)
	for _, line := range followFrames(t, a, 0, 2) {
		if !strings.Contains(line, `"outbox_id":"`+id+`"`) {
			t.Errorf("frame without outbox id %s: %s", id, line)
		}
	}
	// Without --follow the frames are as they were.
	if out := mustExec(t, a, "", "outbox", "--host", "host", "--json"); strings.Contains(out, "outbox_id") {
		t.Errorf("one-shot output = %s", out)
	}
}

func TestOutboxFollowAnswersAnInvalidCursorWithAFrame(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, a *app)
		after   string
		id      bool
	}{
		{"missing outbox", func(*testing.T, *app) {}, "5", false},
		{"empty outbox", func(t *testing.T, a *app) {
			if err := os.MkdirAll(a.Root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(a.Root, "outbox.jsonl"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}, "5", false},
		{"past the end", func(t *testing.T, a *app) {
			mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
		}, "999999", true},
		{"off a line boundary", func(t *testing.T, a *app) {
			mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
		}, "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RECADO_ADDR", "worker")
			a, _ := newTestApp(t, false)
			tc.arrange(t, a)
			want := `{"offset":0,"invalid_cursor":true}` + "\n"
			if tc.id {
				want = `{"offset":0,"outbox_id":"` + firstOutboxID(t, a) + `","invalid_cursor":true}` + "\n"
			}
			out, err := exec(t, a, "", "outbox", "--follow", "--host", "host", "--json", "--after", tc.after)
			if err != nil || out != want {
				t.Fatalf("out = %q, want %q (err %v)", out, want, err)
			}
		})
	}
}

func TestOutboxKeepsRefusingInvalidOffsets(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
	for _, args := range [][]string{
		{"--after", "999999", "--json"},
		{"--after", "1", "--follow"},
		{"--after", "-1", "--follow", "--json"},
	} {
		out, err := exec(t, a, "", append([]string{"outbox", "--host", "host"}, args...)...)
		if exitCode(err) != 2 || out != "" {
			t.Errorf("%v: out %q, exit %d, want none and 2 (err %v)", args, out, exitCode(err), err)
		}
	}
}

func TestOutboxFollowStreamsNewLines(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	cmd := newRootCmd(a)
	cmd.SetArgs([]string{"outbox", "--follow", "--host", "host", "--json"})
	cmd.SetOut(w)
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx); w.Close() }()
	lines := make(chan string, 5)
	go func() {
		s := bufio.NewScanner(r)
		for s.Scan() {
			lines <- s.Text()
		}
	}()
	read := func() string {
		t.Helper()
		select {
		case l := <-lines:
			return l
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for outbox")
			return ""
		}
	}
	if line := read(); !strings.Contains(line, `"caught_up":true`) {
		t.Fatalf("watermark = %s", line)
	}
	mustExec(t, a, "", "send", "recado+upstream://host/one", "new")
	for {
		line := read()
		if strings.Contains(line, `"body":"new"`) {
			break
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("follow did not stop")
	}
}

func TestOutboxSkipsADamagedLineWithOneWarning(t *testing.T) {
	a, _ := newTestApp(t, false)
	t.Setenv("RECADO_ADDR", "worker")
	mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
	mustExec(t, a, "", "send", "recado+upstream://host/one", "second")
	path := filepath.Join(a.Root, "outbox.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := execStreams(t, a, "", "outbox", "--host", "host", "--json")
	if err != nil {
		t.Fatalf("outbox = %v", err)
	}
	if !strings.Contains(out, `"body":"second"`) || strings.Contains(out, `"body":"first"`) {
		t.Fatalf("outbox = %q, want the record behind the damaged line", out)
	}
	if got := strings.Count(stderr, "warning:"); got != 1 {
		t.Fatalf("stderr = %q, want one warning", stderr)
	}
	for _, want := range []string{"outbox.jsonl", "line 1", "byte 0", "skipping damaged record"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(data) {
		t.Fatalf("outbox changed: %q, %v", got, err)
	}
}
