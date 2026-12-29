package relay

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func relayPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	eventually(t, 30*time.Second, "process "+strconv.Itoa(pid)+" to end", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

func TestRelayChecksSendersWhileTheConnectionStaysOpen(t *testing.T) {
	rig := newLogRig(t, `echo '{"offset":0,"caught_up":true}'
sh -c "echo \$\$ > '$dir/child'; exec sleep 300" &
wait`)
	rig.relay.SenderCheckInterval = 100 * time.Millisecond
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rig.relay.Run(ctx, "rpi") }()
	eventually(t, 30*time.Second, "the transport child", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "child"))
		return err == nil
	})
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := os.Remove(filepath.Join(rig.st.Root(), "agents", "manager.json")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		cancel()
		<-done
		t.Fatal("relay kept the connection open with no live sender")
	}
	if ctx.Err() != nil {
		t.Fatal("relay ran until its context ended")
	}
	waitGone(t, child)
	if got, err := os.ReadFile(filepath.Join(rig.dir, "tries")); err != nil || string(got) != "1\n" {
		t.Fatalf("tries = %q, %v; want one connection", got, err)
	}
}

type blockingHarness struct {
	started chan struct{}
	release chan struct{}
	err     error
	pushes  atomic.Int32
}

func (h *blockingHarness) Name() string                   { return "block" }
func (h *blockingHarness) QueuesWhileBusy() bool          { return true }
func (h *blockingHarness) ResumesOnBackgroundExit() bool  { return false }
func (h *blockingHarness) Shims() ([]harness.Shim, error) { return nil, nil }
func (h *blockingHarness) Check() error                   { return nil }
func (h *blockingHarness) Push(store.Agent, harness.Outgoing) error {
	if h.pushes.Add(1) == 1 {
		close(h.started)
	}
	<-h.release
	return h.err
}

func TestRelayDoesNotExitInTheMiddleOfADelivery(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"
echo '{"offset":1,"caught_up":true}'
sh -c "echo \$\$ > '$dir/child'; exec sleep 300" &
wait`)
	rig.relay.SenderCheckInterval = 100 * time.Millisecond
	push := &blockingHarness{started: make(chan struct{}), release: make(chan struct{})}
	rig.relay.Delivery.Harnesses = harness.Set{push}
	rig.envelopeFor(t, "manager")
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid(), Harness: "block"}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rig.relay.Run(ctx, "rpi") }()
	select {
	case <-push.started:
	case <-time.After(30 * time.Second):
		cancel()
		<-done
		t.Fatal("the delivery did not start")
	}
	eventually(t, 30*time.Second, "the transport child", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "child"))
		return err == nil
	})
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := os.Remove(filepath.Join(rig.st.Root(), "agents", "manager.json")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("relay ended in the middle of a delivery: %v", err)
	case <-time.After(time.Second):
	}
	if err := syscall.Kill(child, 0); err != nil {
		t.Fatalf("relay ended the connection in the middle of a delivery: %v", err)
	}
	close(push.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		cancel()
		<-done
		t.Fatal("relay did not end after the delivery")
	}
	if ctx.Err() != nil {
		t.Fatal("relay ran until its context ended")
	}
	if got := push.pushes.Load(); got != 1 {
		t.Fatalf("pushes = %d, want 1", got)
	}
	messages, err := rig.st.Messages("manager")
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %d, %v; want 1", len(messages), err)
	}
	waitGone(t, child)
}

func TestRelaySavesSkippedCursorBeforeReleasingTheInstanceLockAfterSignal(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":1,"outbox_id":"ob1","envelope":%s}\n' "$(cat "$dir/envelope")"
sh -c "echo \$\$ > '$dir/child'; exec sleep 300" &
wait`)
	rig.relay.Now = func() time.Time { return t0 }
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://" + host + "/manager")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid(), Harness: "block"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.Append("manager", env, false); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.dir, "envelope"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}

	inbox := rig.st.MailboxPath("manager")
	synced := make(chan struct{})
	releaseSync := make(chan struct{})
	var syncOnce sync.Once
	rig.st.Fsync = func(f *os.File) error {
		if f.Name() == inbox {
			syncOnce.Do(func() { close(synced) })
			<-releaseSync
			return nil
		}
		return f.Sync()
	}
	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	var saveOnce sync.Once
	var releaseSaveOnce sync.Once
	release := func() { releaseSaveOnce.Do(func() { close(releaseSave) }) }
	rig.relay.saveCursor = func(base string, n int64) error {
		saveOnce.Do(func() { close(saveStarted) })
		<-releaseSave
		return writeCursor(base, n)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var runErr error
	runDone := make(chan struct{})
	go func() {
		runErr = rig.relay.Run(ctx, "rpi")
		close(runDone)
	}()
	var releaseSyncOnce sync.Once
	releaseInbox := func() { releaseSyncOnce.Do(func() { close(releaseSync) }) }
	t.Cleanup(func() {
		releaseInbox()
		release()
		cancel()
		select {
		case <-runDone:
		case <-time.After(30 * time.Second):
		}
	})
	select {
	case <-synced:
	case <-runDone:
		t.Fatalf("relay ended before syncing the skipped mailbox: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not sync the skipped mailbox")
	}
	eventually(t, 30*time.Second, "the transport child", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "child"))
		return err == nil
	})
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	releaseInbox()
	select {
	case <-saveStarted:
	case <-runDone:
		t.Fatalf("relay ended before saving its cursor: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not save its skipped cursor on stop")
	}
	successor, err := tryInstanceLock(rig.base + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if successor != nil {
		store.Unlock(successor)
		t.Fatal("relay released its instance lock before saving its skipped cursor")
	}
	release()
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not end after saving its skipped cursor")
	}
	if cursor, err := readCursor(rig.base); err != nil || cursor != 1 {
		t.Fatalf("cursor = %d, %v; want 1", cursor, err)
	}
	waitGone(t, child)
}

func TestRelayHoldsInstanceLockWhileSavingSkippedCursorBeforeNoSenderExit(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":1,"outbox_id":"ob1","envelope":%s}\n' "$(cat "$dir/envelope")"
sh -c "echo \$\$ > '$dir/child'; exec sleep 300" &
wait`)
	rig.relay.SenderCheckInterval = 10 * time.Millisecond
	rig.relay.Now = func() time.Time { return t0 }
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://" + host + "/manager")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.Append("manager", env, false); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.dir, "envelope"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}

	inbox := rig.st.MailboxPath("manager")
	synced := make(chan struct{})
	releaseSync := make(chan struct{})
	var syncOnce sync.Once
	var releaseSyncOnce sync.Once
	releaseInbox := func() { releaseSyncOnce.Do(func() { close(releaseSync) }) }
	rig.st.Fsync = func(f *os.File) error {
		if f.Name() == inbox {
			syncOnce.Do(func() { close(synced) })
			<-releaseSync
			return nil
		}
		return f.Sync()
	}
	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	var saveOnce sync.Once
	var releaseSaveOnce sync.Once
	release := func() { releaseSaveOnce.Do(func() { close(releaseSave) }) }
	rig.relay.saveCursor = func(base string, n int64) error {
		saveOnce.Do(func() { close(saveStarted) })
		<-releaseSave
		return writeCursor(base, n)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var runErr error
	runDone := make(chan struct{})
	go func() {
		runErr = rig.relay.Run(ctx, "rpi")
		close(runDone)
	}()
	t.Cleanup(func() {
		releaseInbox()
		release()
		cancel()
		select {
		case <-runDone:
		case <-time.After(30 * time.Second):
		}
	})
	select {
	case <-synced:
	case <-runDone:
		t.Fatalf("relay ended before syncing the skipped mailbox: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not sync the skipped mailbox")
	}
	eventually(t, 30*time.Second, "the transport child", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "child"))
		return err == nil
	})
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := os.Remove(filepath.Join(rig.st.Root(), "agents", "manager.json")); err != nil {
		t.Fatal(err)
	}
	releaseInbox()
	select {
	case <-saveStarted:
	case <-runDone:
		t.Fatalf("relay ended before saving its skipped cursor: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not save its skipped cursor before exiting for no live sender")
	}
	successor, err := tryInstanceLock(rig.base + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if successor != nil {
		store.Unlock(successor)
		t.Fatal("relay released its instance lock while its skipped cursor save was held")
	}
	release()
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not end after saving its skipped cursor")
	}
	if cursor, err := readCursor(rig.base); err != nil || cursor != 1 {
		t.Fatalf("cursor = %d, %v; want 1", cursor, err)
	}
	successor, err = tryInstanceLock(rig.base + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if successor == nil {
		t.Fatal("relay did not release its instance lock after saving its skipped cursor")
	}
	store.Unlock(successor)
	waitGone(t, child)
}

func TestRelayKeepsInstanceLockWhenSkippedCursorSaveFailsOnSenderCheck(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":1,"outbox_id":"ob1","envelope":%s}\n' "$(cat "$dir/envelope")"
sh -c "echo \$\$ > '$dir/child'; exec sleep 300" &
wait`)
	rig.relay.SenderCheckInterval = 10 * time.Millisecond
	rig.relay.Now = func() time.Time { return t0 }
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	to, err := addr.Parse("recado+upstream://" + host + "/manager")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.Append("manager", env, false); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.dir, "envelope"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}

	inbox := rig.st.MailboxPath("manager")
	synced := make(chan struct{})
	releaseSync := make(chan struct{})
	var syncOnce sync.Once
	var releaseSyncOnce sync.Once
	releaseInbox := func() { releaseSyncOnce.Do(func() { close(releaseSync) }) }
	rig.st.Fsync = func(f *os.File) error {
		if f.Name() == inbox {
			syncOnce.Do(func() { close(synced) })
			<-releaseSync
			return nil
		}
		return f.Sync()
	}
	attempts := make(chan struct{}, 2)
	var saves atomic.Int32
	rig.relay.saveCursor = func(base string, n int64) error {
		if saves.Add(1) <= 2 {
			select {
			case attempts <- struct{}{}:
			default:
			}
			return errors.New("disk full")
		}
		return writeCursor(base, n)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var runErr error
	runDone := make(chan struct{})
	go func() {
		runErr = rig.relay.Run(ctx, "rpi")
		close(runDone)
	}()
	t.Cleanup(func() {
		releaseInbox()
		cancel()
		select {
		case <-runDone:
		case <-time.After(30 * time.Second):
		}
	})
	select {
	case <-synced:
	case <-runDone:
		t.Fatalf("relay ended before syncing the skipped mailbox: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not sync the skipped mailbox")
	}
	eventually(t, 30*time.Second, "the transport child", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "child"))
		return err == nil
	})
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := os.Remove(filepath.Join(rig.st.Root(), "agents", "manager.json")); err != nil {
		t.Fatal(err)
	}
	releaseInbox()
	for i := 1; i <= 2; i++ {
		select {
		case <-attempts:
		case <-runDone:
			t.Fatalf("relay ended after save attempt %d: %v", i-1, runErr)
		case <-time.After(30 * time.Second):
			t.Fatalf("relay did not retry the skipped cursor save after attempt %d", i-1)
		}
		successor, err := tryInstanceLock(rig.base + ".lock")
		if err != nil {
			t.Fatal(err)
		}
		if successor != nil {
			store.Unlock(successor)
			t.Fatalf("relay released its instance lock after failed save attempt %d", i)
		}
	}
	cancel()
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not end after its context was cancelled")
	}
	if cursor, err := readCursor(rig.base); err != nil || cursor != 1 {
		t.Fatalf("cursor = %d, %v; want 1", cursor, err)
	}
	successor, err := tryInstanceLock(rig.base + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if successor == nil {
		t.Fatal("relay did not release its instance lock on cancel")
	}
	store.Unlock(successor)
	waitGone(t, child)
}

func TestRelayHoldsInstanceLockUntilCursorIsSavedAfterSignal(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"
echo '{"offset":1,"caught_up":true}'
sh -c "echo \$\$ > '$dir/child'; exec sleep 300" &
wait`)
	push := &blockingHarness{started: make(chan struct{}), release: make(chan struct{})}
	rig.relay.Delivery.Harnesses = harness.Set{push}
	rig.envelopeFor(t, "manager")
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid(), Harness: "block"}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSave) }) }
	rig.relay.saveCursor = func(base string, n int64) error {
		close(saveStarted)
		<-releaseSave
		return writeCursor(base, n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var runErr error
	runDone := make(chan struct{})
	go func() {
		runErr = rig.relay.Run(ctx, "rpi")
		close(runDone)
	}()
	var stopPushOnce sync.Once
	stopPush := func() { stopPushOnce.Do(func() { close(push.release) }) }
	t.Cleanup(func() {
		stopPush()
		release()
		cancel()
		select {
		case <-runDone:
		case <-time.After(30 * time.Second):
		}
	})
	select {
	case <-push.started:
	case <-runDone:
		t.Fatalf("relay ended before its delivery started: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("delivery did not start")
	}
	eventually(t, 30*time.Second, "the transport child", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "child"))
		return err == nil
	})
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	stopPush()
	select {
	case <-saveStarted:
	case <-runDone:
		t.Fatalf("relay ended before saving its cursor: %v", runErr)
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not reach the cursor save")
	}
	if err := syscall.Kill(child, 0); err != nil {
		t.Fatalf("relay ended the connection while its cursor save was held: %v", err)
	}
	successor, err := tryInstanceLock(rig.base + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if successor != nil {
		store.Unlock(successor)
		t.Fatal("relay released its instance lock while the cursor save was held")
	}

	release()
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("relay did not end after saving its cursor")
	}
	waitGone(t, child)
	if cursor, err := readCursor(rig.base); err != nil || cursor != 1 {
		t.Fatalf("cursor = %d, %v; want 1", cursor, err)
	}
	successor, err = tryInstanceLock(rig.base + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if successor == nil {
		t.Fatal("relay did not release its instance lock")
	}
	store.Unlock(successor)
}

func TestRelayEndsAfterSignalWhenDeliveryOrSaveFails(t *testing.T) {
	tests := []struct {
		name    string
		pushErr error
		saveErr error
	}{
		{"delivery fails", errors.New("push failed"), nil},
		{"save fails", nil, errors.New("disk full")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newLogRig(t, `printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"`)
			rig.envelopeFor(t, "manager")
			releasePush := make(chan struct{})
			var releasePushOnce sync.Once
			closePush := func() { releasePushOnce.Do(func() { close(releasePush) }) }
			if tt.pushErr == nil {
				closePush()
			}
			push := &blockingHarness{started: make(chan struct{}), release: releasePush, err: tt.pushErr}
			rig.relay.Delivery.Harnesses = harness.Set{push}
			if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid(), Harness: "block"}); err != nil {
				t.Fatal(err)
			}
			if err := rig.relay.Enroll("rpi", "manager"); err != nil {
				t.Fatal(err)
			}
			saveStarted := make(chan struct{})
			releaseSave := make(chan struct{})
			var releaseSaveOnce sync.Once
			closeSave := func() { releaseSaveOnce.Do(func() { close(releaseSave) }) }
			var saveOnce sync.Once
			if tt.saveErr != nil {
				rig.relay.saveCursor = func(string, int64) error {
					saveOnce.Do(func() { close(saveStarted) })
					<-releaseSave
					return tt.saveErr
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(func() {
				closePush()
				closeSave()
				cancel()
			})
			var runErr error
			runDone := make(chan struct{})
			go func() {
				runErr = rig.relay.Run(ctx, "rpi")
				close(runDone)
			}()
			started := push.started
			if tt.saveErr != nil {
				started = saveStarted
			}
			select {
			case <-started:
			case <-runDone:
				t.Fatalf("relay ended before the failure point: %v", runErr)
			case <-time.After(30 * time.Second):
				t.Fatal("relay did not reach the failure point")
			}
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if tt.pushErr != nil {
				closePush()
			} else {
				closeSave()
			}
			select {
			case <-runDone:
				if runErr != nil {
					t.Fatal(runErr)
				}
			case <-time.After(10 * time.Second):
				cancel()
				<-runDone
				t.Fatal("relay deadlocked after the delivery or cursor save failed")
			}
			if ctx.Err() != nil {
				t.Fatal("relay ran until its context ended")
			}
		})
	}
}

func TestRelayEndsAfterSignalFollowingAStationaryEnvelopeFrame(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":0,"outbox_id":"ob1","envelope":%s}\n' "$(cat "$dir/envelope")"
echo $$ > "$dir/child"
exec sleep 300`)
	rig.envelopeFor(t, "manager")
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var runErr error
	runDone := make(chan struct{})
	go func() {
		runErr = rig.relay.Run(ctx, "rpi")
		close(runDone)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-runDone:
		case <-time.After(30 * time.Second):
		}
	})
	eventually(t, 30*time.Second, "the stationary frame delivered", func() bool {
		messages, err := rig.st.Messages("manager")
		return err == nil && len(messages) == 1
	})
	rig.printed(t, "child")
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(5 * time.Second):
		cancel()
		<-runDone
		t.Fatal("relay hung after a signal following a frame that did not move the cursor")
	}
	if ctx.Err() != nil {
		t.Fatal("relay ran until its context ended")
	}
	waitGone(t, child)
}

func TestRelayEndsForNoLiveSenderFollowingAStationaryEnvelopeFrame(t *testing.T) {
	rig := newLogRig(t, `printf '{"offset":0,"outbox_id":"ob1","envelope":%s}\n' "$(cat "$dir/envelope")"
echo $$ > "$dir/child"
exec sleep 300`)
	rig.relay.SenderCheckInterval = 10 * time.Millisecond
	rig.envelopeFor(t, "manager")
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var runErr error
	runDone := make(chan struct{})
	go func() {
		runErr = rig.relay.Run(ctx, "rpi")
		close(runDone)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-runDone:
		case <-time.After(30 * time.Second):
		}
	})
	eventually(t, 30*time.Second, "the stationary frame delivered", func() bool {
		messages, err := rig.st.Messages("manager")
		return err == nil && len(messages) == 1
	})
	rig.printed(t, "child")
	child := relayPID(t, filepath.Join(rig.dir, "child"))
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := os.Remove(filepath.Join(rig.st.Root(), "agents", "manager.json")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatal(runErr)
		}
	case <-time.After(5 * time.Second):
		cancel()
		<-runDone
		t.Fatal("relay did not exit after checking for live senders following a frame that did not move the cursor")
	}
	if ctx.Err() != nil {
		t.Fatal("relay ran until its context ended")
	}
	waitGone(t, child)
}

func TestRelayHoldsInstanceLockWhileSavingCursor(t *testing.T) {
	tests := []struct {
		name   string
		script string
		push   bool
	}{
		{
			name: "delivered envelope",
			script: `printf '{"offset":1,"envelope":%s}\n' "$(cat "$dir/envelope")"
echo '{"offset":1,"caught_up":true}'`,
			push: true,
		},
		{
			name:   "watermark without an envelope",
			script: `echo '{"offset":1,"caught_up":true}'`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newLogRig(t, tt.script)
			rig.relay.SenderCheckInterval = 10 * time.Millisecond
			if tt.push {
				rig.envelopeFor(t, "manager")
				releasePush := make(chan struct{})
				close(releasePush)
				rig.relay.Delivery.Harnesses = harness.Set{&blockingHarness{started: make(chan struct{}), release: releasePush}}
			}
			if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid(), Harness: "block"}); err != nil {
				t.Fatal(err)
			}
			if err := rig.relay.Enroll("rpi", "manager"); err != nil {
				t.Fatal(err)
			}
			saveStarted := make(chan struct{})
			releaseSave := make(chan struct{})
			var saveOnce sync.Once
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseSave) }) }
			rig.relay.saveCursor = func(base string, n int64) error {
				saveOnce.Do(func() { close(saveStarted) })
				<-releaseSave
				return writeCursor(base, n)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			var runErr error
			runDone := make(chan struct{})
			go func() {
				runErr = rig.relay.Run(ctx, "rpi")
				close(runDone)
			}()
			t.Cleanup(func() {
				release()
				cancel()
				select {
				case <-runDone:
				case <-time.After(30 * time.Second):
				}
			})
			select {
			case <-saveStarted:
			case <-runDone:
				t.Fatalf("relay ended before saving its cursor: %v", runErr)
			case <-time.After(30 * time.Second):
				t.Fatal("relay did not reach its cursor save")
			}
			if err := rig.st.Register(store.Agent{ID: "manager", PID: deadPID, Harness: "block"}); err != nil {
				t.Fatal(err)
			}
			// Let sender checks run while the save is held and no Sender is live.
			time.Sleep(500 * time.Millisecond)
			successor, err := tryInstanceLock(rig.base + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			if successor != nil {
				store.Unlock(successor)
				t.Fatal("relay released its instance lock while the cursor save was held")
			}
			release()
			select {
			case <-runDone:
				if runErr != nil {
					t.Fatal(runErr)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("relay did not end after saving its cursor")
			}
			if cursor, err := readCursor(rig.base); err != nil || cursor != 1 {
				t.Fatalf("cursor = %d, %v; want 1", cursor, err)
			}
			successor, err = tryInstanceLock(rig.base + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			if successor == nil {
				t.Fatal("relay did not release its instance lock")
			}
			store.Unlock(successor)
		})
	}
}

func TestRelayWithNoLiveSenderSkipsTheReconnectDelay(t *testing.T) {
	rig := newLogRig(t, `if [ "$n" = 5 ]; then
	rm "$root/agents/manager.json"
	: > "$dir/parked"
fi
echo 'ssh: refused' >&2
exit 255`)
	if err := rig.st.Register(store.Agent{ID: "manager", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if err := rig.relay.Enroll("rpi", "manager"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rig.relay.Run(ctx, "rpi") }()
	eventually(t, 30*time.Second, "the last sender to go", func() bool {
		_, err := os.Stat(filepath.Join(rig.dir, "parked"))
		return err == nil
	})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatal("relay waited out the reconnection delay with no live sender")
	}
	if ctx.Err() != nil {
		t.Fatal("relay ran until its context ended")
	}
}
