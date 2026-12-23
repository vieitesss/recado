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
	start := time.Now()
	frames := followLive(t, a)
	// One on the first poll, then one every 2s. Each wait counts from the frame
	// before, so a slow start takes nothing from the next one, and the times
	// count from before the stream, so a late reader does not fail them.
	// Not outboxHeartbeat: this test is what guards its value.
	const every = 2 * time.Second
	nextFrame(t, frames, 2600*time.Millisecond)
	nextFrame(t, frames, 2600*time.Millisecond)
	if took := time.Since(start); took < every {
		t.Errorf("an idle stream wrote its second watermark within %v, want one every %v", took, every)
	}
	select {
	case <-frames:
		if took := time.Since(start); took < 2*every {
			t.Errorf("an idle stream wrote its third watermark within %v, want one every %v", took, every)
		}
	case <-time.After(500 * time.Millisecond):
	}
}

// noHeartbeat leaves an idle stream only its first watermark, so that every later
// frame is there because of a message however slow the machine is. Call it before
// followLive: the heartbeat is restored once the stream has ended.
func noHeartbeat(t *testing.T) {
	t.Helper()
	usual := outboxHeartbeat
	outboxHeartbeat = time.Hour
	t.Cleanup(func() { outboxHeartbeat = usual })
}

func TestOutboxFollowSendsANewMessageWellBeforeTheHeartbeat(t *testing.T) {
	t.Setenv("RECADO_ADDR", "worker")
	a, _ := newTestApp(t, false)
	noHeartbeat(t)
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
	noHeartbeat(t)
	frames := followLive(t, a)
	first := nextFrame(t, frames, time.Second)
	time.Sleep(500 * time.Millisecond)
	mustExec(t, a, "", "send", "recado+upstream://other/two", "not for this host")
	if f := nextFrame(t, frames, time.Second); !f.CaughtUp || f.Offset <= first.Offset {
		t.Fatalf("frame after another host's message = %+v, want a watermark past %d", f, first.Offset)
	}
}
