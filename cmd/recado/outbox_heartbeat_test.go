package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

type followedFrame struct {
	Offset   int64 `json:"offset"`
	CaughtUp bool  `json:"caught_up"`
	Envelope *struct {
		Body string `json:"body"`
	} `json:"envelope"`
}

// followLive runs outbox --follow --json until the test ends and returns each
// frame as it is written, the first watermark included.
func followLive(t *testing.T, a *app) <-chan followedFrame {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	cmd := newRootCmd(a)
	cmd.SetArgs([]string{"outbox", "--follow", "--host", "host", "--json"})
	cmd.SetOut(w)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.CloseWithError(cmd.ExecuteContext(ctx))
	}()
	frames := make(chan followedFrame, 100)
	go func() {
		s := bufio.NewScanner(r)
		for s.Scan() {
			var f followedFrame
			if json.Unmarshal(s.Bytes(), &f) == nil {
				frames <- f
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		r.Close()
		<-done
	})
	return frames
}

func nextFrame(t *testing.T, frames <-chan followedFrame, within time.Duration) followedFrame {
	t.Helper()
	select {
	case f := <-frames:
		return f
	case <-time.After(within):
		t.Fatalf("no frame within %v", within)
		return followedFrame{}
	}
}

func TestOutboxFollowWritesFewWatermarksWhileIdle(t *testing.T) {
	a, _ := newTestApp(t, false)
	frames := followLive(t, a)
	got := 0
	for end := time.After(2600 * time.Millisecond); ; {
		select {
		case <-frames:
			got++
			continue
		case <-end:
		}
		break
	}
	// One on the first poll, then one every 2s.
	if got != 2 {
		t.Errorf("an idle stream wrote %d watermarks in 2.6s, want 2", got)
	}
}

func TestOutboxFollowSendsANewMessageWellBeforeTheHeartbeat(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	frames := followLive(t, a)
	nextFrame(t, frames, time.Second)
	time.Sleep(500 * time.Millisecond)
	mustExec(t, a, "", "send", "recado+upstream://host/one", "first")
	// Nothing was written while idle, so the message is the next frame.
	if f := nextFrame(t, frames, time.Second); f.Envelope == nil || f.Envelope.Body != "first" {
		t.Fatalf("frame after the idle stream = %+v, want the message", f)
	}
}

func TestOutboxFollowWritesAWatermarkPastAnotherHostsMessage(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	frames := followLive(t, a)
	first := nextFrame(t, frames, time.Second)
	time.Sleep(500 * time.Millisecond)
	mustExec(t, a, "", "send", "recado+upstream://other/two", "not for this host")
	if f := nextFrame(t, frames, time.Second); !f.CaughtUp || f.Offset <= first.Offset {
		t.Fatalf("frame after another host's message = %+v, want a watermark past %d", f, first.Offset)
	}
}
