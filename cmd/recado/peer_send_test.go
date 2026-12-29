package main

import (
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/peer"
	"github.com/vieitesss/recado/internal/store"
)

func runPeerCLI(t *testing.T, bed *listenerBed, who, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := bed.command(bed.bin, args...)
	cmd.Env = envWith(bed.env, map[string]string{"RECADO_ADDR": who})
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mustPeerCLI(t *testing.T, bed *listenerBed, who, stdin string, args ...string) string {
	t.Helper()
	out, err := runPeerCLI(t, bed, who, stdin, args...)
	if err != nil {
		t.Fatalf("recado %v: %v: %s", args, err, out)
	}
	return out
}

func storedMessages(t *testing.T, bed *listenerBed, agent string) []store.Message {
	t.Helper()
	msgs, err := bed.st.Messages(agent)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func assertNoRelayFor(t *testing.T, node *listenerNode) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(node.state, "relay")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state has relay enrollment for a Peer send: %v", err)
	}
	batch, err := store.At(node.state).ReadOutbox(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 0 || len(batch.Others) != 0 {
		t.Errorf("Outbox holds records after a direct send: %+v", batch)
	}
}

func assertNoFilesFor(t *testing.T, node *listenerNode) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(node.state, "files")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sender copied files into its state: %v", err)
	}
}

func assertNoFilesForMessage(t *testing.T, node *listenerNode, id string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(node.state, "files", id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sender copied files for message %s into its state: %v", id, err)
	}
}

func TestPeerSendAskReplyDirectWithFiles(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedA.register("asker", os.Getpid())
	bedB.register("worker", os.Getpid())
	procA := bedA.startListener(bedA.bin)
	bedA.waitRunning(procA)
	bedA.waitListening(alpha.listen)
	procB := bedB.startListener(bedB.bin)
	bedB.waitRunning(procB)
	bedB.waitListening(beta.listen)

	dir := t.TempDir()
	fileA := filepath.Join(dir, "alpha.txt")
	fileB := filepath.Join(dir, "beta.txt")
	writeAttachment(t, fileA, []byte("ALPHA-FILE"))
	writeAttachment(t, fileB, []byte("BETA-FILE"))

	// alpha send -> beta worker, with a file
	out := mustPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "first", "--file", fileA, "--json")
	sent1 := decode[sent](t, out)
	if sent1.ID == "" || sent1.Short == "" || sent1.To != "recado://beta/worker" || sent1.Pushed || sent1.Gone {
		t.Fatalf("send --json = %+v", sent1)
	}
	assertNoRelayFor(t, alpha)
	assertNoFilesFor(t, alpha)
	workerMsgs := storedMessages(t, bedB, "worker")
	if len(workerMsgs) != 1 || workerMsgs[0].Envelope.ID != sent1.ID {
		t.Fatalf("beta worker mailbox = %+v, want one message %s", workerMsgs, sent1.ID)
	}
	msg := workerMsgs[0]
	wantFrom, _ := addr.Parse("recado://alpha/asker")
	if msg.Envelope.From != wantFrom || !msg.Envelope.To.IsLocal() || msg.Envelope.Body != "first" || msg.Envelope.Kind != envelope.KindMessage {
		t.Errorf("stored message = %+v", msg.Envelope)
	}
	if len(msg.Envelope.Attachments) != 1 || msg.Envelope.Attachments[0].Name != "alpha.txt" {
		t.Fatalf("stored attachments = %+v, want alpha.txt", msg.Envelope.Attachments)
	}
	if got, err := os.ReadFile(msg.Envelope.Attachments[0].Path); err != nil || string(got) != "ALPHA-FILE" {
		t.Fatalf("beta stored file = %q, %v; want ALPHA-FILE", got, err)
	}

	// beta reply -> alpha asker, with a file
	out = mustPeerCLI(t, bedB, "worker", "", "reply", workerMsgs[0].Short, "beta answer", "--file", fileB, "--json")
	sent2 := decode[sent](t, out)
	if sent2.ID == "" || sent2.To != "recado://alpha/asker" {
		t.Fatalf("reply --json = %+v", sent2)
	}
	assertNoRelayFor(t, beta)
	assertNoFilesForMessage(t, beta, sent2.ID)
	askerMsgs := storedMessages(t, bedA, "asker")
	if len(askerMsgs) != 1 || askerMsgs[0].Envelope.ID != sent2.ID {
		t.Fatalf("alpha asker mailbox = %+v, want one message %s", askerMsgs, sent2.ID)
	}
	reply := askerMsgs[0].Envelope
	if reply.Kind != envelope.KindAnswer || reply.ReplyTo != sent1.ID || reply.Body != "beta answer" {
		t.Errorf("reply envelope = %+v", reply)
	}
	wantReplyFrom, _ := addr.Parse("recado://beta/worker")
	if reply.From != wantReplyFrom {
		t.Errorf("reply from = %s, want %s", reply.From, wantReplyFrom)
	}
	if len(reply.Attachments) != 1 || reply.Attachments[0].Name != "beta.txt" {
		t.Fatalf("reply attachments = %+v, want beta.txt", reply.Attachments)
	}
	if got, err := os.ReadFile(reply.Attachments[0].Path); err != nil || string(got) != "BETA-FILE" {
		t.Fatalf("alpha stored file = %q, %v; want BETA-FILE", got, err)
	}

	// beta send -> alpha asker
	out = mustPeerCLI(t, bedB, "worker", "", "send", "recado://alpha/asker", "beta sends", "--json")
	sent3 := decode[sent](t, out)
	askerMsgs = storedMessages(t, bedA, "asker")
	if len(askerMsgs) != 2 || askerMsgs[1].Envelope.ID != sent3.ID || askerMsgs[1].Envelope.Kind != envelope.KindMessage {
		t.Fatalf("alpha asker mailbox after beta send = %+v", askerMsgs)
	}

	// alpha ask -> beta worker, with a file
	out = mustPeerCLI(t, bedA, "asker", "", "ask", "recado://beta/worker", "alpha asks", "--file", fileA, "--json")
	sent4 := decode[sent](t, out)
	workerMsgs = storedMessages(t, bedB, "worker")
	if len(workerMsgs) != 2 || workerMsgs[1].Envelope.ID != sent4.ID || workerMsgs[1].Envelope.Kind != envelope.KindQuestion {
		t.Fatalf("beta worker mailbox after alpha ask = %+v", workerMsgs)
	}

	// alpha reply -> beta worker, answering beta's send
	out = mustPeerCLI(t, bedA, "asker", "", "reply", askerMsgs[1].Short, "alpha answers", "--file", fileB, "--json")
	sent5 := decode[sent](t, out)
	workerMsgs = storedMessages(t, bedB, "worker")
	if len(workerMsgs) != 3 || workerMsgs[2].Envelope.ID != sent5.ID ||
		workerMsgs[2].Envelope.Kind != envelope.KindAnswer || workerMsgs[2].Envelope.ReplyTo != sent3.ID {
		t.Fatalf("beta worker mailbox after alpha reply = %+v", workerMsgs)
	}

	// beta ask -> alpha asker
	out = mustPeerCLI(t, bedB, "worker", "", "ask", "recado://alpha/asker", "beta asks", "--json")
	sent6 := decode[sent](t, out)
	askerMsgs = storedMessages(t, bedA, "asker")
	if len(askerMsgs) != 3 || askerMsgs[2].Envelope.ID != sent6.ID || askerMsgs[2].Envelope.Kind != envelope.KindQuestion {
		t.Fatalf("alpha asker mailbox after beta ask = %+v", askerMsgs)
	}
	assertNoRelayFor(t, alpha)
	assertNoRelayFor(t, beta)
}

func TestPeerSendRefusedUnknownAgent(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	procB := bedB.startListener(bedB.bin)
	bedB.waitRunning(procB)
	bedB.waitListening(beta.listen)

	out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/nobody", "lost")
	if err == nil {
		t.Fatalf("send to an unknown agent succeeded: %s", out)
	}
	for _, want := range []string{`machine "beta"`, "refused", "unknown agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("error output %q, want %q", out, want)
		}
	}
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 1 {
		t.Errorf("refusal printed more than one line: %q", out)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 0 {
		t.Errorf("refused message reached beta: %+v", msgs)
	}
	assertNoRelayFor(t, alpha)
}

func TestPeerSendOffDoesNotFallBack(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)

	start := time.Now()
	out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "hello")
	if err != nil {
		t.Fatalf("send to an off Peer failed instead of holding: %v: %s", err, out)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("send to an off Peer took %v, want at most 10s", elapsed)
	}
	for _, want := range []string{"held for machine", `machine "beta"`, "unreachable"} {
		if !strings.Contains(out, want) {
			t.Errorf("held output %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "message was not sent") || strings.Contains(out, "cannot tell") {
		t.Errorf("held output %q looks like a refusal or uncertainty", out)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 0 {
		t.Errorf("off Peer stored messages: %+v", msgs)
	}
	held, herr := bedA.st.HeldForPeer("beta1111")
	if herr != nil || len(held) != 1 || held[0].Envelope.Body != "hello" {
		t.Errorf("alpha held queue = %+v, %v; want one message for beta", held, herr)
	}
	assertNoRelayFor(t, alpha)
}

func TestPeerSendWrongKeyNamesMachineAdd(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	p, err := alpha.reg.LookupPeer("beta")
	if err != nil {
		t.Fatal(err)
	}
	p.Key = alpha.key.Fingerprint()
	if err := alpha.reg.SetPeer(p); err != nil {
		t.Fatal(err)
	}
	procB := bedB.startListener(bedB.bin)
	bedB.waitRunning(procB)
	bedB.waitListening(beta.listen)

	out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "hello")
	if err != nil {
		t.Fatalf("send with a wrong pinned key failed instead of holding: %v: %s", err, out)
	}
	for _, want := range []string{"held for machine", `machine "beta"`, "recado machine add"} {
		if !strings.Contains(out, want) {
			t.Errorf("held output %q, want %q", out, want)
		}
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 0 {
		t.Errorf("wrong key stored messages: %+v", msgs)
	}
	assertNoRelayFor(t, alpha)
}

func TestPeerSendKeyRejectedByPeerIsNotSent(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	bedA.noSender()
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	srv := startKeyRejectingPeer(t, beta)
	pointPeerAt(t, alpha, "beta", srv.addr)

	out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "hello")
	if err != nil {
		t.Fatalf("send rejected on the key failed instead of holding: %v: %s", err, out)
	}
	for _, want := range []string{"held for machine", `machine "beta"`, "recado machine add"} {
		if !strings.Contains(out, want) {
			t.Errorf("held output %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "cannot tell") || strings.Contains(out, "message was not sent") {
		t.Errorf("held output %q looks like uncertainty or refusal", out)
	}
	if got := srv.attempts.Load(); got != 1 {
		t.Errorf("attempts = %d, want 1", got)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 0 {
		t.Errorf("key-rejected send stored messages: %+v", msgs)
	}
	assertNoRelayFor(t, alpha)
}

func TestPeerSendTooLargeRefusedBeforeSending(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	bedA := newListenerBed(t, alpha)
	bedB := newListenerBed(t, beta)
	body := strings.Repeat("x", peer.MaxEnvelopeBytes+1)

	out, err := runPeerCLI(t, bedA, "asker", body, "send", "recado://beta/worker", "-")
	if err == nil {
		t.Fatalf("oversized send succeeded: %s", out)
	}
	for _, want := range []string{"refused", "byte limit"} {
		if !strings.Contains(out, want) {
			t.Errorf("error output %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "unreachable") {
		t.Errorf("oversized send tried the network: %q", out)
	}
	if msgs := storedMessages(t, bedB, "worker"); len(msgs) != 0 {
		t.Errorf("oversized message reached beta: %+v", msgs)
	}
	assertNoRelayFor(t, alpha)
}

type swallowedResponseWriter struct {
	header http.Header
}

func (w *swallowedResponseWriter) Header() http.Header         { return w.header }
func (w *swallowedResponseWriter) WriteHeader(int)             {}
func (w *swallowedResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *swallowedResponseWriter) Flush()                      {}

type droppingPeerServer struct {
	addr     string
	attempts atomic.Int32
}

func startDroppingPeer(t *testing.T, node *listenerNode, drops int) *droppingPeerServer {
	t.Helper()
	st, err := store.Open(node.state)
	if err != nil {
		t.Fatal(err)
	}
	service := &deliver.Service{
		Store:           st,
		Harnesses:       harness.Set{&harness.Fake{Dir: t.TempDir()}},
		Machines:        node.reg,
		SendPeerContext: peer.SenderContext(node.reg),
	}
	real := &peer.Server{Service: service, Machines: node.reg, Key: node.key}
	dp := &droppingPeerServer{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if int(dp.attempts.Add(1)) <= drops {
			real.ServeHTTP(&swallowedResponseWriter{header: make(http.Header)}, r)
			panic(http.ErrAbortHandler)
		}
		real.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, real.TLSConfig())
	srv := &http.Server{Handler: handler, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(tlsLn)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	dp.addr = ln.Addr().String()
	return dp
}

func start503Peer(t *testing.T, node *listenerNode) *droppingPeerServer {
	t.Helper()
	st, err := store.Open(node.state)
	if err != nil {
		t.Fatal(err)
	}
	service := &deliver.Service{
		Store:           st,
		Harnesses:       harness.Set{&harness.Fake{Dir: t.TempDir()}},
		Machines:        node.reg,
		SendPeerContext: peer.SenderContext(node.reg),
	}
	real := &peer.Server{Service: service, Machines: node.reg, Key: node.key}
	dp := &droppingPeerServer{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dp.attempts.Add(1)
		real.ServeHTTP(&swallowedResponseWriter{header: make(http.Header)}, r)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, real.TLSConfig())
	srv := &http.Server{Handler: handler, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(tlsLn)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	dp.addr = ln.Addr().String()
	return dp
}

type countingListener struct {
	net.Listener
	accepts *atomic.Int32
}

func (l *countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return conn, err
}

func startKeyRejectingPeer(t *testing.T, node *listenerNode) *droppingPeerServer {
	t.Helper()
	real := &peer.Server{Machines: node.reg, Key: node.key}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dp := &droppingPeerServer{}
	cl := &countingListener{Listener: ln, accepts: &dp.attempts}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler ran after the client key was rejected")
		w.WriteHeader(http.StatusInternalServerError)
	})
	tlsLn := tls.NewListener(cl, real.TLSConfig())
	srv := &http.Server{Handler: handler, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(tlsLn)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	dp.addr = ln.Addr().String()
	return dp
}

func startBad200Peer(t *testing.T, node *listenerNode, badAttempts int, answer func(http.ResponseWriter)) *droppingPeerServer {
	t.Helper()
	st, err := store.Open(node.state)
	if err != nil {
		t.Fatal(err)
	}
	service := &deliver.Service{
		Store:           st,
		Harnesses:       harness.Set{&harness.Fake{Dir: t.TempDir()}},
		Machines:        node.reg,
		SendPeerContext: peer.SenderContext(node.reg),
	}
	real := &peer.Server{Service: service, Machines: node.reg, Key: node.key}
	dp := &droppingPeerServer{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dp.attempts.Add(1)
		if int(n) <= badAttempts {
			real.ServeHTTP(&swallowedResponseWriter{header: make(http.Header)}, r)
			answer(w)
			return
		}
		real.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, real.TLSConfig())
	srv := &http.Server{Handler: handler, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(tlsLn)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	dp.addr = ln.Addr().String()
	return dp
}

func pointPeerAt(t *testing.T, node *listenerNode, name, address string) {
	t.Helper()
	p, err := node.reg.LookupPeer(name)
	if err != nil {
		t.Fatal(err)
	}
	p.Address = address
	if err := node.reg.SetPeer(p); err != nil {
		t.Fatal(err)
	}
}

func TestPeerSend503AfterStoreRetriesAndCannotTell(t *testing.T) {
	alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
	beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
	alpha.pin(beta)
	beta.pin(alpha)
	bedA := newListenerBed(t, alpha)
	bedA.noSender()
	bedB := newListenerBed(t, beta)
	bedB.register("worker", os.Getpid())
	srv := start503Peer(t, beta)
	pointPeerAt(t, alpha, "beta", srv.addr)

	out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "hello")
	if err != nil {
		t.Fatalf("send after 503 failed instead of holding: %v: %s", err, out)
	}
	msgs := storedMessages(t, bedB, "worker")
	if len(msgs) != 1 {
		t.Fatalf("beta worker mailbox = %+v, want one message", msgs)
	}
	if got := srv.attempts.Load(); got != 2 {
		t.Errorf("attempts = %d, want 2", got)
	}
	for _, want := range []string{"held for machine", `machine "beta"`, "503"} {
		if !strings.Contains(out, want) {
			t.Errorf("held output %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "cannot tell") {
		t.Errorf("held output %q says the outcome is uncertain", out)
	}
	held, herr := bedA.st.HeldForPeer("beta1111")
	if herr != nil || len(held) != 1 || held[0].Envelope.ID != msgs[0].Envelope.ID {
		t.Errorf("alpha held queue = %+v, %v; want %s", held, herr, msgs[0].Envelope.ID)
	}
	assertNoRelayFor(t, alpha)
}

func TestPeerSend200WithoutIDRetriesAndCannotTell(t *testing.T) {
	variants := []struct {
		name   string
		answer func(http.ResponseWriter)
	}{
		{
			name: "empty body",
			answer: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
			},
		},
		{
			name: "cut short",
			answer: func(w http.ResponseWriter) {
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":`))
				w.(http.Flusher).Flush()
			},
		},
		{
			name: "another id",
			answer: func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"id":"01OTHERID00000000000000000"}`))
			},
		},
		{
			name: "too long",
			answer: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("x", (1<<20)+1)))
			},
		},
	}
	for _, variant := range variants {
		for _, tc := range []struct {
			name      string
			bad       int
			uncertain bool
		}{
			{name: "retry succeeds", bad: 1},
			{name: "retry also without id", bad: 2, uncertain: true},
		} {
			t.Run(variant.name+"/"+tc.name, func(t *testing.T) {
				alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
				beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
				alpha.pin(beta)
				beta.pin(alpha)
				bedA := newListenerBed(t, alpha)
				bedA.noSender()
				bedB := newListenerBed(t, beta)
				bedB.register("worker", os.Getpid())
				srv := startBad200Peer(t, beta, tc.bad, variant.answer)
				pointPeerAt(t, alpha, "beta", srv.addr)

				out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "hello", "--json")
				msgs := storedMessages(t, bedB, "worker")
				if len(msgs) != 1 {
					t.Fatalf("beta worker mailbox = %+v, want one message", msgs)
				}
				if got := srv.attempts.Load(); got != 2 {
					t.Errorf("attempts = %d, want 2", got)
				}
				if !tc.uncertain {
					if err != nil {
						t.Fatalf("send after a bad 200: %v: %s", err, out)
					}
					sent := decode[sent](t, out)
					if sent.ID != msgs[0].Envelope.ID {
						t.Errorf("sent id = %q, want stored %q", sent.ID, msgs[0].Envelope.ID)
					}
				} else {
					if err != nil {
						t.Fatalf("send after two bad 200s failed instead of holding: %v: %s", err, out)
					}
					if strings.Contains(out, "message was not sent") || strings.Contains(out, "cannot tell") {
						t.Errorf("held output %q looks like refusal or uncertainty", out)
					}
					for _, want := range []string{"held for machine", `machine "beta"`, `"state": "held"`} {
						if !strings.Contains(out, want) {
							t.Errorf("held output %q, want %q", out, want)
						}
					}
				}
				assertNoRelayFor(t, alpha)
			})
		}
	}
}

func TestPeerSendLostAnswerRetriesOnceAndStoresOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		drops int
		lossy bool
	}{
		{name: "lost once", drops: 1},
		{name: "lost twice", drops: 2, lossy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alpha := newListenerNode(t, "alpha", "alpha1111", listenerLoopbackAddr(t))
			beta := newListenerNode(t, "beta", "beta1111", listenerLoopbackAddr(t))
			alpha.pin(beta)
			beta.pin(alpha)
			bedA := newListenerBed(t, alpha)
			bedA.noSender()
			bedB := newListenerBed(t, beta)
			bedB.register("worker", os.Getpid())
			drop := startDroppingPeer(t, beta, tc.drops)
			pointPeerAt(t, alpha, "beta", drop.addr)

			out, err := runPeerCLI(t, bedA, "asker", "", "send", "recado://beta/worker", "hello", "--json")
			msgs := storedMessages(t, bedB, "worker")
			if len(msgs) != 1 {
				t.Fatalf("beta worker mailbox = %+v, want one message", msgs)
			}
			if got := drop.attempts.Load(); got != 2 {
				t.Errorf("attempts = %d, want 2", got)
			}
			if !tc.lossy {
				if err != nil {
					t.Fatalf("send after a lost answer: %v: %s", err, out)
				}
				sent := decode[sent](t, out)
				if sent.ID != msgs[0].Envelope.ID {
					t.Errorf("sent id = %q, want stored %q", sent.ID, msgs[0].Envelope.ID)
				}
			} else {
				if err != nil {
					t.Fatalf("send after two lost answers failed instead of holding: %v: %s", err, out)
				}
				if strings.Contains(out, "cannot tell") {
					t.Errorf("held output %q says the outcome is uncertain", out)
				}
				for _, want := range []string{"held for machine", `machine "beta"`, `"state": "held"`} {
					if !strings.Contains(out, want) {
						t.Errorf("held output %q, want %q", out, want)
					}
				}
			}
			assertNoRelayFor(t, alpha)
		})
	}
}
