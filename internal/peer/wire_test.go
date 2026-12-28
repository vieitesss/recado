package peer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/attachment"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type testNode struct {
	name    string
	id      string
	reg     *machine.Registry
	key     *Key
	st      *store.Store
	log     *lockedBuffer
	httpSrv *http.Server
	addr    string
}

func newTestNode(t *testing.T, name string, header, body time.Duration) *testNode {
	t.Helper()
	dir := t.TempDir()
	machinesPath := filepath.Join(dir, "config", "machines.toml")
	reg := &machine.Registry{Path: machinesPath, Kinds: machine.DefaultKinds()}
	id, err := reg.SelfID()
	if err != nil {
		t.Fatal(err)
	}
	key, err := Load(machinesPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &harness.Fake{Dir: filepath.Join(dir, "fake")}
	svc := &deliver.Service{Store: st, Harnesses: harness.Set{fake}, Machines: reg}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := &testNode{
		name: name,
		id:   id,
		reg:  reg,
		key:  key,
		st:   st,
		log:  &lockedBuffer{},
		addr: ln.Addr().String(),
	}
	srv := &Server{
		Service:       svc,
		Machines:      reg,
		Key:           key,
		Log:           n.log,
		HeaderTimeout: header,
		BodyTimeout:   body,
	}
	n.httpSrv = srv.HTTPServer()
	n.httpSrv.ErrorLog = log.New(io.Discard, "", 0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.httpSrv.ServeTLS(ln, "", "")
	}()
	t.Cleanup(func() {
		_ = n.httpSrv.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("server %s did not stop", name)
		}
	})
	return n
}

func pin(t *testing.T, from, to *testNode) {
	t.Helper()
	if err := from.reg.SetPeer(machine.Peer{
		Name:    to.name,
		ID:      to.id,
		Address: to.addr,
		Key:     to.key.Fingerprint(),
	}); err != nil {
		t.Fatal(err)
	}
}

func newPair(t *testing.T) (*testNode, *testNode) {
	t.Helper()
	alpha := newTestNode(t, "alpha", 0, 0)
	beta := newTestNode(t, "beta", 0, 0)
	pin(t, alpha, beta)
	pin(t, beta, alpha)
	return alpha, beta
}

func (n *testNode) client() *Client {
	return &Client{Key: n.key, SelfID: n.id, Log: n.log}
}

func mustPeer(t *testing.T, from *testNode, to *testNode) machine.Peer {
	t.Helper()
	p, err := from.reg.LookupPeer(to.name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func registerAgent(t *testing.T, n *testNode, id, name string) {
	t.Helper()
	if err := n.st.Register(store.Agent{
		ID:      id,
		Harness: "fake",
		Name:    name,
		CWD:     "/work/" + id,
		PID:     os.Getpid(),
		Started: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func newEnvelope(t *testing.T, fromAgent, toAgent, body string) envelope.Envelope {
	t.Helper()
	env, err := envelope.New(addr.Local(fromAgent), addr.Local(toAgent), envelope.KindMessage, body, nil)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func mailboxMessages(t *testing.T, n *testNode, id string) []store.Message {
	t.Helper()
	msgs, err := n.st.Messages(id)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func allMessageIDs(t *testing.T, n *testNode) map[string]string {
	t.Helper()
	ids, err := n.st.MessageIDs(func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func assertNoLocalPaths(t *testing.T, reason string, n *testNode) {
	t.Helper()
	for _, path := range []string{n.st.Root(), n.reg.Path, filepath.Dir(n.reg.Path)} {
		if strings.Contains(reason, path) {
			t.Errorf("reason %q contains local path %q", reason, path)
		}
	}
}

func closedAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestLoopbackStoresAfterSync(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)
	var once sync.Once
	beta.st.Fsync = func(f *os.File) error {
		if filepath.Base(f.Name()) == "inbox.jsonl" {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		return nil
	}

	env := newEnvelope(t, "sender", "recv-1", "secret body text")
	resCh := make(chan Result, 1)
	go func() {
		resCh <- alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("server did not reach the sync")
	}
	select {
	case res := <-resCh:
		t.Fatalf("client got %+v before the message was synced", res)
	default:
	}
	releaseNow()
	select {
	case res := <-resCh:
		if res.Outcome != Stored || res.Err != nil {
			t.Fatalf("Send = %+v, want stored", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client did not get an acknowledgement after the sync")
	}

	msgs := mailboxMessages(t, beta, "recv-1")
	if len(msgs) != 1 || msgs[0].Envelope.ID != env.ID {
		t.Fatalf("mailbox = %+v, want one message %s", msgs, env.ID)
	}
	wantFrom, err := addr.Parse("recado://alpha/sender")
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].Envelope.From != wantFrom {
		t.Errorf("stored from = %s, want %s", msgs[0].Envelope.From, wantFrom)
	}
	if msgs[0].Envelope.To != addr.Local("recv-1") {
		t.Errorf("stored to = %s, want local recv-1", msgs[0].Envelope.To)
	}
	if msgs[0].Envelope.Body != "secret body text" {
		t.Errorf("stored body = %q", msgs[0].Envelope.Body)
	}
}

func TestHandshakeRefusals(t *testing.T) {
	t.Run("no certificate", func(t *testing.T) {
		_, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		cfg := &tls.Config{
			MinVersion:         tls.VersionTLS13,
			MaxVersion:         tls.VersionTLS13,
			InsecureSkipVerify: true,
		}
		conn, err := tls.Dial("tcp", beta.addr, cfg)
		if err == nil {
			defer conn.Close()
			if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			_, err = conn.Read(make([]byte, 1))
			if err == nil {
				t.Fatal("TLS connection without a client certificate was accepted")
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("server did not reject a connection without a client certificate")
			}
		}
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})

	t.Run("unpinned key then pin without restart", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		thirdDir := t.TempDir()
		thirdKey, err := Load(filepath.Join(thirdDir, "recado", "machines.toml"))
		if err != nil {
			t.Fatal(err)
		}
		var thirdLog lockedBuffer
		client := &Client{Key: thirdKey, SelfID: "third-id", Log: &thirdLog}
		p := mustPeer(t, alpha, beta)
		res := client.Send(context.Background(), p, newEnvelope(t, "sender", "recv-1", "hi"))
		if res.Outcome != TryAgain || !errors.Is(res.Err, ErrKey) {
			t.Fatalf("Send with unpinned key = %+v, want try again with key failure", res)
		}
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
		// Pinning the key on the running server must work without a restart.
		if err := beta.reg.SetPeer(machine.Peer{
			Name:    "third",
			ID:      "third-id",
			Address: beta.addr,
			Key:     thirdKey.Fingerprint(),
		}); err != nil {
			t.Fatal(err)
		}
		res = client.Send(context.Background(), p, newEnvelope(t, "sender", "recv-1", "hi"))
		if res.Outcome != Stored {
			t.Fatalf("Send after pinning = %+v, want stored", res)
		}
		if msgs := mailboxMessages(t, beta, "recv-1"); len(msgs) != 1 {
			t.Fatalf("stored messages = %d, want 1", len(msgs))
		}
	})

	t.Run("wrong server key", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		thirdDir := t.TempDir()
		thirdKey, err := Load(filepath.Join(thirdDir, "recado", "machines.toml"))
		if err != nil {
			t.Fatal(err)
		}
		p := mustPeer(t, alpha, beta)
		p.Key = thirdKey.Fingerprint()
		res := alpha.client().Send(context.Background(), p, newEnvelope(t, "sender", "recv-1", "hi"))
		if res.Outcome != TryAgain || !errors.Is(res.Err, ErrKey) {
			t.Fatalf("Send with wrong server key = %+v, want try again with key failure", res)
		}
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})

	t.Run("TLS 1.2 is refused", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		cfg := &tls.Config{
			MinVersion:         tls.VersionTLS12,
			MaxVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
			Certificates:       []tls.Certificate{alpha.key.Certificate()},
		}
		conn, err := tls.Dial("tcp", beta.addr, cfg)
		if err == nil {
			conn.Close()
			t.Fatal("TLS 1.2 handshake succeeded")
		}
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})
}

func TestRefusals(t *testing.T) {
	t.Run("mismatched from", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		client := &Client{Key: alpha.key, SelfID: "other-id", Log: alpha.log}
		env := newEnvelope(t, "sender", "recv-1", "TOP SECRET BODY")
		res := client.Send(context.Background(), mustPeer(t, alpha, beta), env)
		if res.Outcome != Refused || res.Code != refusedSender {
			t.Fatalf("Send = %+v, want refused sender", res)
		}
		assertNoLocalPaths(t, res.Reason, beta)
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
		serverLog, clientLog := beta.log.String(), alpha.log.String()
		for _, want := range []string{"from mismatch", "alpha", alpha.id, env.ID} {
			if !strings.Contains(serverLog, want) {
				t.Errorf("server log %q lacks %q", serverLog, want)
			}
		}
		for _, want := range []string{"refused sender", "beta", beta.id, env.ID} {
			if !strings.Contains(clientLog, want) {
				t.Errorf("client log %q lacks %q", clientLog, want)
			}
		}
		if strings.Contains(serverLog, env.Body) || strings.Contains(clientLog, env.Body) {
			t.Errorf("logs contain the body: server %q client %q", serverLog, clientLog)
		}
	})

	t.Run("to naming another id", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		p := mustPeer(t, alpha, beta)
		p.ID = "another-id"
		env := newEnvelope(t, "sender", "recv-1", "TOP SECRET BODY")
		res := alpha.client().Send(context.Background(), p, env)
		if res.Outcome != Refused || res.Code != refusedInvalid {
			t.Fatalf("Send = %+v, want refused invalid", res)
		}
		assertNoLocalPaths(t, res.Reason, beta)
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
		if strings.Contains(beta.log.String(), env.Body) {
			t.Error("server log contains the body")
		}
	})

	t.Run("unknown recipient", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		env := newEnvelope(t, "sender", "ghost", "TOP SECRET BODY")
		res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env)
		if res.Outcome != Refused || res.Code != refusedRecipient {
			t.Fatalf("Send = %+v, want refused recipient", res)
		}
		assertNoLocalPaths(t, res.Reason, beta)
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
		if strings.Contains(beta.log.String(), env.Body) || strings.Contains(alpha.log.String(), env.Body) {
			t.Error("logs contain the body")
		}
	})

	t.Run("invalid attachment", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		env := newEnvelope(t, "sender", "recv-1", "TOP SECRET BODY")
		env.Attachments = []envelope.Attachment{{Name: "../escape", Data: []byte("x")}}
		res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env)
		if res.Outcome != Refused || res.Code != refusedInvalid {
			t.Fatalf("Send = %+v, want refused invalid", res)
		}
		assertNoLocalPaths(t, res.Reason, beta)
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
		if strings.Contains(beta.log.String(), env.Body) {
			t.Error("server log contains the body")
		}
	})
}

func TestServerFaultIsBare503(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")
	dir := filepath.Dir(beta.st.MailboxPath("recv-1"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(beta.st.MailboxPath("recv-1"), []byte("{bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := newEnvelope(t, "sender", "recv-1", "fault")
	body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
	if err != nil {
		t.Fatal(err)
	}
	resp, data := postRaw(t, alpha, beta, http.MethodPost, messagePath, body)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body %q, want 503", resp.StatusCode, data)
	}
	if len(data) != 0 {
		t.Fatalf("503 body = %q, want bare", data)
	}

	env2 := newEnvelope(t, "sender", "recv-1", "fault again")
	res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env2)
	if res.Outcome != TryAgain || res.Code != "" {
		t.Fatalf("Send = %+v, want try again without refusal", res)
	}
}

func TestRepeatStoredOnceAndAfterRecipientMoved(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")
	p := mustPeer(t, alpha, beta)
	env := newEnvelope(t, "sender", "worker", "once")

	for i := 0; i < 2; i++ {
		res := alpha.client().Send(context.Background(), p, env)
		if res.Outcome != Stored {
			t.Fatalf("Send #%d = %+v, want stored", i+1, res)
		}
	}
	if msgs := mailboxMessages(t, beta, "recv-1"); len(msgs) != 1 {
		t.Fatalf("recv-1 mailbox has %d messages, want 1", len(msgs))
	}

	if err := beta.st.UpdateAgent("recv-1", func(a *store.Agent) bool {
		a.Name = "retired"
		return true
	}); err != nil {
		t.Fatal(err)
	}
	registerAgent(t, beta, "recv-2", "worker")
	res := alpha.client().Send(context.Background(), p, env)
	if res.Outcome != Stored {
		t.Fatalf("Send after name moved = %+v, want stored", res)
	}
	if msgs := mailboxMessages(t, beta, "recv-1"); len(msgs) != 1 {
		t.Fatalf("recv-1 mailbox has %d messages, want 1", len(msgs))
	}
	if msgs := mailboxMessages(t, beta, "recv-2"); len(msgs) != 0 {
		t.Fatalf("recv-2 mailbox has %d messages, want 0", len(msgs))
	}
	if ids := allMessageIDs(t, beta); len(ids) != 1 {
		t.Fatalf("stored ids = %v, want only the first", ids)
	}
}

func envWithEncodedSize(t *testing.T, from, to *testNode, size int) envelope.Envelope {
	t.Helper()
	env := newEnvelope(t, "sender", "recv-1", "")
	base, err := json.Marshal(wireEnvelope(env, from.id, to.id))
	if err != nil {
		t.Fatal(err)
	}
	fill := size - len(base)
	if fill < 0 {
		t.Fatalf("size %d is below the envelope overhead %d", size, len(base))
	}
	env.Body = strings.Repeat("a", fill)
	got, err := json.Marshal(wireEnvelope(env, from.id, to.id))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != size {
		t.Fatalf("encoded size = %d, want %d", len(got), size)
	}
	return env
}

func postRaw(t *testing.T, from *testNode, to *testNode, method, path string, body []byte) (*http.Response, []byte) {
	t.Helper()
	cfg, err := from.client().tlsConfig(mustPeer(t, from, to))
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	req, err := http.NewRequest(method, "https://"+to.addr+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestSizeLimitBothSidesAndAttachmentsFit(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")

	over := envWithEncodedSize(t, alpha, beta, MaxEnvelopeBytes+1)

	t.Run("client refuses before connecting", func(t *testing.T) {
		p := mustPeer(t, alpha, beta)
		p.Address = closedAddress(t)
		res := alpha.client().Send(context.Background(), p, over)
		if res.Outcome != Refused || res.Code != refusedTooLarge {
			t.Fatalf("Send = %+v, want refused too_large", res)
		}
		assertNoLocalPaths(t, res.Reason, beta)
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})

	t.Run("server refuses one byte over", func(t *testing.T) {
		body, err := json.Marshal(wireEnvelope(over, alpha.id, beta.id))
		if err != nil {
			t.Fatal(err)
		}
		if len(body) != MaxEnvelopeBytes+1 {
			t.Fatalf("body length = %d, want %d", len(body), MaxEnvelopeBytes+1)
		}
		resp, data := postRaw(t, alpha, beta, http.MethodPost, messagePath, body)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body %s)", resp.StatusCode, data)
		}
		var refusal refusalResponse
		if err := json.Unmarshal(data, &refusal); err != nil {
			t.Fatal(err)
		}
		if refusal.Refused != refusedTooLarge || refusal.Reason == "" {
			t.Fatalf("refusal = %+v, want too_large with reason", refusal)
		}
		assertNoLocalPaths(t, refusal.Reason, beta)
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})

	t.Run("5 MiB of attachments fits", func(t *testing.T) {
		env := newEnvelope(t, "sender", "recv-1", "with files")
		env.Attachments = []envelope.Attachment{{
			Name: "big.bin",
			Data: bytes.Repeat([]byte("x"), attachment.MaxBytes),
		}}
		body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
		if err != nil {
			t.Fatal(err)
		}
		if len(body) > MaxEnvelopeBytes {
			t.Fatalf("encoded message is %d bytes, want at most %d", len(body), MaxEnvelopeBytes)
		}
		res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env)
		if res.Outcome != Stored {
			t.Fatalf("Send = %+v, want stored", res)
		}
		msgs := mailboxMessages(t, beta, "recv-1")
		if len(msgs) != 1 {
			t.Fatalf("mailbox has %d messages, want 1", len(msgs))
		}
		atts := msgs[0].Envelope.Attachments
		if len(atts) != 1 || atts[0].Name != "big.bin" || atts[0].Path == "" {
			t.Fatalf("stored attachments = %+v", atts)
		}
		info, err := os.Stat(atts[0].Path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != attachment.MaxBytes {
			t.Fatalf("stored attachment size = %d, want %d", info.Size(), attachment.MaxBytes)
		}
	})
}

type fakeServer struct {
	addr string
	srv  *http.Server
}

func newFakeServer(t *testing.T, key *Key, handler http.HandlerFunc) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: handler,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			MaxVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{key.Certificate()},
			ClientAuth:   tls.RequireAnyClientCert,
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeTLS(ln, "", "")
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return &fakeServer{addr: ln.Addr().String(), srv: srv}
}

func TestClientTryAgainResponses(t *testing.T) {
	alpha, beta := newPair(t)
	env := newEnvelope(t, "sender", "recv-1", "hello")
	cases := []struct {
		name    string
		handler func(t *testing.T, env envelope.Envelope, followed *atomic.Bool) http.HandlerFunc
	}{
		{
			name: "bare 404",
			handler: func(*testing.T, envelope.Envelope, *atomic.Bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				}
			},
		},
		{
			name: "500",
			handler: func(*testing.T, envelope.Envelope, *atomic.Bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte("oops"))
				}
			},
		},
		{
			name: "redirect not followed",
			handler: func(t *testing.T, env envelope.Envelope, followed *atomic.Bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/followed" {
						followed.Store(true)
						_ = json.NewEncoder(w).Encode(ackResponse{ID: env.ID})
						return
					}
					w.Header().Set("Location", "/followed")
					w.WriteHeader(http.StatusFound)
				}
			},
		},
		{
			name: "200 with another id",
			handler: func(*testing.T, envelope.Envelope, *atomic.Bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewEncoder(w).Encode(ackResponse{ID: envelope.NewID()})
				}
			},
		},
		{
			name: "4xx without refused",
			handler: func(*testing.T, envelope.Envelope, *atomic.Bool) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"refused":""}`))
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var followed atomic.Bool
			fake := newFakeServer(t, beta.key, tc.handler(t, env, &followed))
			p := machine.Peer{
				Name:    "beta",
				ID:      beta.id,
				Address: fake.addr,
				Key:     beta.key.Fingerprint(),
			}
			res := alpha.client().Send(context.Background(), p, env)
			if res.Outcome != TryAgain || res.Err == nil {
				t.Fatalf("Send = %+v, want try again with a cause", res)
			}
			if followed.Load() {
				t.Fatal("client followed the redirect")
			}
		})
	}
}

func TestPeerRemovedWhileConnectionOpen(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")
	p := mustPeer(t, alpha, beta)
	cfg, err := alpha.client().tlsConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", beta.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)

	sendOnConn := func(env envelope.Envelope) (*http.Response, []byte, error) {
		body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
		if err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequest(http.MethodPost, "https://"+beta.addr+messagePath, bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if err := req.Write(conn); err != nil {
			return nil, nil, err
		}
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			return nil, nil, err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, data, err
	}

	first := newEnvelope(t, "sender", "recv-1", "first")
	resp, data, err := sendOnConn(first)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d body %s", resp.StatusCode, data)
	}
	if msgs := mailboxMessages(t, beta, "recv-1"); len(msgs) != 1 {
		t.Fatalf("first message not stored")
	}

	if err := beta.reg.RemovePeer("alpha"); err != nil {
		t.Fatal(err)
	}
	second := newEnvelope(t, "sender", "recv-1", "second")
	resp, data, err = sendOnConn(second)
	if err == nil {
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("second request on open connection succeeded: %s", data)
		}
		var refusal refusalResponse
		if json.Unmarshal(data, &refusal) == nil && refusal.Refused != "" && refusal.Refused != refusedSender {
			t.Errorf("second refusal = %+v, want sender or closed", refusal)
		}
	}
	ids := allMessageIDs(t, beta)
	if ids[first.ID] == "" {
		t.Error("first message is missing")
	}
	if ids[second.ID] != "" {
		t.Error("second message was stored after its Peer was removed")
	}
}

func rawConn(t *testing.T, alpha, beta *testNode) *tls.Conn {
	t.Helper()
	cfg, err := alpha.client().tlsConfig(mustPeer(t, alpha, beta))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.Dial("tcp", beta.addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestServerStalledTimeoutAndIsolation(t *testing.T) {
	t.Run("headers and body time out", func(t *testing.T) {
		alpha := newTestNode(t, "alpha", 0, 0)
		beta := newTestNode(t, "beta", 120*time.Millisecond, 120*time.Millisecond)
		pin(t, alpha, beta)
		pin(t, beta, alpha)
		registerAgent(t, beta, "recv-1", "worker")

		for _, tc := range []struct {
			name string
			raw  string
		}{
			{
				name: "headers",
				raw:  "POST /v1/messages HTTP/1.1\r\nHost: " + beta.addr + "\r\n",
			},
			{
				name: "body",
				raw:  "POST /v1/messages HTTP/1.1\r\nHost: " + beta.addr + "\r\nContent-Length: 100\r\n\r\n{\"",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				conn := rawConn(t, alpha, beta)
				if _, err := io.WriteString(conn, tc.raw); err != nil {
					conn.Close()
					t.Fatal(err)
				}
				if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
					conn.Close()
					t.Fatal(err)
				}
				buf := make([]byte, 4096)
				for {
					_, err := conn.Read(buf)
					if err == nil {
						continue
					}
					if ne, ok := err.(net.Error); ok && ne.Timeout() {
						t.Fatalf("stalled %s stayed open past the server timeout", tc.name)
					}
					break
				}
				conn.Close()
			})
		}
		if ids := allMessageIDs(t, beta); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})

	t.Run("slow peer does not delay another", func(t *testing.T) {
		alpha := newTestNode(t, "alpha", 0, 0)
		beta := newTestNode(t, "beta", 5*time.Second, 5*time.Second)
		pin(t, alpha, beta)
		pin(t, beta, alpha)
		registerAgent(t, beta, "recv-1", "worker")

		stalled := rawConn(t, alpha, beta)
		defer stalled.Close()
		if _, err := io.WriteString(stalled,
			"POST /v1/messages HTTP/1.1\r\nHost: "+beta.addr+"\r\nContent-Length: 100\r\n\r\n{\""); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		res := alpha.client().Send(ctx, mustPeer(t, alpha, beta), newEnvelope(t, "sender", "recv-1", "fast"))
		if res.Outcome != Stored {
			t.Fatalf("normal Send while peer stalls = %+v, want stored", res)
		}
	})
}

func TestClientContextLimitsRequest(t *testing.T) {
	alpha, beta := newPair(t)
	entered := make(chan struct{})
	fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-r.Context().Done()
	})
	p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	res := alpha.client().Send(ctx, p, newEnvelope(t, "sender", "recv-1", "slow"))
	if res.Outcome != TryAgain || !errors.Is(res.Err, context.DeadlineExceeded) {
		t.Fatalf("Send = %+v, want try again with context deadline", res)
	}
	select {
	case <-entered:
	default:
		t.Fatal("fake server did not receive the request")
	}
}

func TestBarePathsMethodsAndInvalidEnvelope(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")

	resp, data := postRaw(t, alpha, beta, http.MethodGet, messagePath, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || len(data) != 0 {
		t.Fatalf("GET message path = %d %q, want bare 405", resp.StatusCode, data)
	}
	resp, data = postRaw(t, alpha, beta, http.MethodPost, "/other", nil)
	if resp.StatusCode != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("POST other path = %d %q, want bare 404", resp.StatusCode, data)
	}
	resp, data = postRaw(t, alpha, beta, http.MethodPost, messagePath, []byte("{not json"))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid JSON status = %d, want 422", resp.StatusCode)
	}
	var refusal refusalResponse
	if err := json.Unmarshal(data, &refusal); err != nil {
		t.Fatal(err)
	}
	if refusal.Refused != refusedInvalid || refusal.Reason == "" {
		t.Fatalf("invalid JSON refusal = %+v, want invalid with reason", refusal)
	}
	assertNoLocalPaths(t, refusal.Reason, beta)
	if ids := allMessageIDs(t, beta); len(ids) != 0 {
		t.Fatalf("stored messages = %v, want none", ids)
	}
}

func TestUnreachableIsNotAKeyFailure(t *testing.T) {
	alpha, beta := newPair(t)
	p := mustPeer(t, alpha, beta)
	p.Address = closedAddress(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res := alpha.client().Send(ctx, p, newEnvelope(t, "sender", "recv-1", "hi"))
	if res.Outcome != TryAgain {
		t.Fatalf("Send = %+v, want try again", res)
	}
	if !errors.Is(res.Err, ErrUnreachable) {
		t.Fatalf("Send error = %v, want unreachable cause", res.Err)
	}
	if errors.Is(res.Err, ErrKey) {
		t.Fatalf("Send error = %v, must not look like a key failure", res.Err)
	}
}
