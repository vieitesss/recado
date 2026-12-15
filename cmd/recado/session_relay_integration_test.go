package main

import (
	"context"
	"fmt"
	"os"
	osExec "os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/store"
)

func TestSessionStartStartsRelayRepliesAndExits(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "recado")
	build := osExec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	localHome := filepath.Join(dir, "local")
	remoteHome := filepath.Join(dir, "remote")
	config := filepath.Join(dir, "config")
	local, err := store.Open(filepath.Join(localHome, "recado"))
	if err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	// The transport invokes the built recado with the remote state directory.
	script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) shift 2 ;;
    *) break ;;
  esac
done
shift
unset RECADO_STATE_DIR
export XDG_STATE_HOME=%q
exec "$@"
`, remoteHome)
	if err = os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"XDG_STATE_HOME="+localHome,
		"XDG_CONFIG_HOME="+config,
		"RECADO_STATE_DIR=",
		"RECADO_HARNESS=pi",
		"RECADO_ADDR=manager",
		"RECADO_PID="+strconv.Itoa(os.Getpid()),
	)
	run := func(e []string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		c := osExec.CommandContext(ctx, bin, args...)
		c.Env = e
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("recado %v: %v: %s", args, err, out)
		}
		return string(out)
	}

	// No local agent is registered yet, so machine add enrolls nobody.
	run(env, "machine", "add", "rpi", "ssh", "rpi")
	if _, err := os.Stat(filepath.Join(localHome, "recado", "relay")); !os.IsNotExist(err) {
		t.Fatalf("machine add created relay state before a local session: %v", err)
	}

	// A remote agent replies upstream with no local send preceding it.
	remoteEnv := append(env, "XDG_STATE_HOME="+remoteHome, "RECADO_ADDR=worker")
	run(remoteEnv, "send", "recado+upstream://"+host+"/manager", "answer")

	// Session start alone starts the relay for the configured machine.
	run(env, "hook", "pi", "session-start")

	deadline := time.Now().Add(8 * time.Second)
	for {
		msgs, err := local.Messages("manager")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) > 0 {
			if len(msgs) != 1 || msgs[0].Envelope.Body != "answer" ||
				msgs[0].Envelope.From.String() != "recado://rpi/worker" ||
				msgs[0].Envelope.To.String() != "recado://local/manager" {
				t.Fatalf("return = %+v", msgs)
			}
			break
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(localHome, "recado", "relay", "rpi.log"))
			t.Fatalf("relay did not return the upstream reply; log: %s", log)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if data, err := os.ReadFile(filepath.Join(localHome, "recado", "relay", "rpi.senders")); err != nil || string(data) != "manager\n" {
		t.Fatalf("senders = %q, %v; want manager enrolled", data, err)
	}
	lockPath := filepath.Join(localHome, "recado", "relay", "rpi.lock")
	if relayLockFree(lockPath) {
		t.Fatal("relay exited while the local agent was still alive")
	}

	// Once no enrolled local agent is alive, the relay exits.
	if err = local.Register(store.Agent{ID: "manager"}); err != nil {
		t.Fatal(err)
	}
	for !relayLockFree(lockPath) {
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(localHome, "recado", "relay", "rpi.log"))
			t.Fatalf("relay did not exit after the local agent died; log: %s", log)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func relayLockFree(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return true
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}
