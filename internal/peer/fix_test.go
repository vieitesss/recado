package peer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

func TestKeyFailureClassification(t *testing.T) {
	broken := func(t *testing.T, res Result) {
		t.Helper()
		if res.Outcome != TryAgain {
			t.Fatalf("Send = %+v, want try again", res)
		}
		if errors.Is(res.Err, ErrKey) {
			t.Fatalf("Send error = %v, want a broken connection, not a key failure", res.Err)
		}
		if !errors.Is(res.Err, ErrUnreachable) {
			t.Fatalf("Send error = %v, want an unreachable cause", res.Err)
		}
	}
	loop := 20

	t.Run("close during handshake", func(t *testing.T) {
		cli := newTestNode(t, "cli", 0, 0)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()
		defer func() { _ = ln.Close(); <-done }()
		p := machine.Peer{Name: "srv", ID: "srv-id", Address: ln.Addr().String(), Key: cli.key.Fingerprint()}
		env := newEnvelope(t, "sender", "recv", "hi")
		for i := 0; i < loop; i++ {
			res := cli.client().Send(context.Background(), p, env)
			broken(t, res)
		}
	})

	t.Run("reset during handshake", func(t *testing.T) {
		cli := newTestNode(t, "cli", 0, 0)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
				_ = conn.Close()
			}
		}()
		defer func() { _ = ln.Close(); <-done }()
		p := machine.Peer{Name: "srv", ID: "srv-id", Address: ln.Addr().String(), Key: cli.key.Fingerprint()}
		env := newEnvelope(t, "sender", "recv", "hi")
		for i := 0; i < loop; i++ {
			res := cli.client().Send(context.Background(), p, env)
			broken(t, res)
		}
	})

	t.Run("close after handshake", func(t *testing.T) {
		cli := newTestNode(t, "cli", 0, 0)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		cfg := &tls.Config{
			MinVersion:   tls.VersionTLS13,
			MaxVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{cli.key.Certificate()},
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					s := tls.Server(c, cfg)
					if err := s.Handshake(); err != nil {
						_ = c.Close()
						return
					}
					_ = s.Close()
				}(conn)
			}
		}()
		defer func() { _ = ln.Close(); <-done }()
		p := machine.Peer{Name: "srv", ID: "srv-id", Address: ln.Addr().String(), Key: cli.key.Fingerprint()}
		env := newEnvelope(t, "sender", "recv", "hi")
		for i := 0; i < loop; i++ {
			res := cli.client().Send(context.Background(), p, env)
			broken(t, res)
		}
	})

	t.Run("port is not TLS", func(t *testing.T) {
		cli := newTestNode(t, "cli", 0, 0)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
				}(conn)
			}
		}()
		defer func() { _ = ln.Close(); <-done }()
		p := machine.Peer{Name: "srv", ID: "srv-id", Address: ln.Addr().String(), Key: cli.key.Fingerprint()}
		env := newEnvelope(t, "sender", "recv", "hi")
		for i := 0; i < loop; i++ {
			res := cli.client().Send(context.Background(), p, env)
			broken(t, res)
		}
	})

	t.Run("rejected certificate with a 6 MiB body", func(t *testing.T) {
		srv := newTestNode(t, "srv", 0, 0)
		cli := newTestNode(t, "cli", 0, 0)
		p := machine.Peer{Name: srv.name, ID: srv.id, Address: srv.addr, Key: srv.key.Fingerprint()}
		c := &Client{Key: cli.key, SelfID: cli.id}
		env := newEnvelope(t, "sender", "recv", "hi")
		env.Body = strings.Repeat("x", 6<<20)
		for i := 0; i < loop; i++ {
			res := c.Send(context.Background(), p, env)
			if res.Outcome != TryAgain || !errors.Is(res.Err, ErrKey) {
				t.Fatalf("Send #%d = %+v, want try again with key failure", i+1, res)
			}
		}
		if ids := allMessageIDs(t, srv); len(ids) != 0 {
			t.Fatalf("stored messages = %v, want none", ids)
		}
	})
}

func TestPostErrorFindsKeyRejectionHiddenByTransportClose(t *testing.T) {
	alert := &net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")}
	if err := postError(net.ErrClosed, alert); !errors.Is(err, ErrKey) {
		t.Fatalf("postError(closed, cert alert) = %v, want key failure", err)
	}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	for _, readErr := range []error{nil, reset} {
		err := postError(net.ErrClosed, readErr)
		if errors.Is(err, ErrKey) || !errors.Is(err, ErrUnreachable) {
			t.Fatalf("postError(closed, %v) = %v, want unreachable", readErr, err)
		}
	}
}

func TestUnpinnedOnOpenConnection(t *testing.T) {
	t.Run("bare 403 and closed", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		cfg, err := alpha.client().tlsConfig(mustPeer(t, alpha, beta))
		if err != nil {
			t.Fatal(err)
		}
		conn, err := tls.Dial("tcp", beta.addr, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		send := func(env envelope.Envelope) (*http.Response, []byte, error) {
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
		resp, data, err := send(first)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("first status = %d body %s", resp.StatusCode, data)
		}
		if err := beta.reg.RemovePeer(alpha.name); err != nil {
			t.Fatal(err)
		}
		second := newEnvelope(t, "sender", "recv-1", "second")
		resp, data, err = send(second)
		if err != nil {
			t.Fatalf("second request on open connection failed before a response: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("second status = %d body %q, want bare 403", resp.StatusCode, data)
		}
		var refusal refusalResponse
		if json.Unmarshal(data, &refusal) == nil && refusal.Refused != "" {
			t.Fatalf("second answer = %s, want bare 403 without refused", data)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := br.ReadByte(); err == nil {
			t.Fatal("connection stayed open after the unpinned 403")
		} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("connection stayed open after the unpinned 403 (read timed out)")
		}
		ids := allMessageIDs(t, beta)
		if ids[first.ID] == "" {
			t.Error("first message is missing")
		}
		if ids[second.ID] != "" {
			t.Error("second message was stored after its Peer was removed")
		}
	})

	t.Run("client treats bare 403 as a key problem", func(t *testing.T) {
		alpha, beta := newPair(t)
		fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusForbidden)
		})
		p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
		res := alpha.client().Send(context.Background(), p, newEnvelope(t, "sender", "recv-1", "hi"))
		if res.Outcome != TryAgain || !errors.Is(res.Err, ErrKey) {
			t.Fatalf("Send = %+v, want try again with key failure", res)
		}
	})

	t.Run("session tickets are off", func(t *testing.T) {
		otherDir := t.TempDir()
		otherKey, err := Load(filepath.Join(otherDir, "recado", "machines.toml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name   string
			change func(t *testing.T, srv, cli *testNode)
		}{
			{
				name: "removed",
				change: func(t *testing.T, srv, cli *testNode) {
					if err := srv.reg.RemovePeer(cli.name); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "re-keyed",
				change: func(t *testing.T, srv, cli *testNode) {
					if err := srv.reg.SetPeer(machine.Peer{
						Name:    cli.name,
						ID:      cli.id,
						Address: cli.addr,
						Key:     otherKey.Fingerprint(),
					}); err != nil {
						t.Fatal(err)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := newTestNode(t, "srv", 0, 0)
				cli := newTestNode(t, "cli", 0, 0)
				pin(t, srv, cli)
				registerAgent(t, srv, "recv-1", "worker")
				cache := tls.NewLRUClientSessionCache(16)
				tlsCfg := &tls.Config{
					MinVersion:         tls.VersionTLS13,
					MaxVersion:         tls.VersionTLS13,
					Certificates:       []tls.Certificate{cli.key.Certificate()},
					InsecureSkipVerify: true,
					ClientSessionCache: cache,
				}
				c1, err := tls.Dial("tcp", srv.addr, tlsCfg)
				if err != nil {
					t.Fatal(err)
				}
				env := newEnvelope(t, "sender", "recv-1", "hi")
				body, err := json.Marshal(wireEnvelope(env, cli.id, srv.id))
				if err != nil {
					c1.Close()
					t.Fatal(err)
				}
				req, err := http.NewRequest(http.MethodPost, "https://"+srv.addr+messagePath, bytes.NewReader(body))
				if err != nil {
					c1.Close()
					t.Fatal(err)
				}
				if err := req.Write(c1); err != nil {
					c1.Close()
					t.Fatal(err)
				}
				br := bufio.NewReader(c1)
				resp, err := http.ReadResponse(br, req)
				if err != nil {
					c1.Close()
					t.Fatal(err)
				}
				_, _ = io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					c1.Close()
					t.Fatalf("first status = %d", resp.StatusCode)
				}
				// Let a session ticket arrive, if the server sends one.
				_ = c1.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
				buf := make([]byte, 1)
				_, _ = c1.Read(buf)
				_ = c1.Close()

				tc.change(t, srv, cli)
				c2, err := tls.Dial("tcp", srv.addr, tlsCfg)
				if err != nil {
					return
				}
				defer c2.Close()
				if c2.ConnectionState().DidResume {
					t.Fatalf("resumed handshake after peer was %s", tc.name)
				}
				req2, err := http.NewRequest(http.MethodPost, "https://"+srv.addr+messagePath, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				if err := req2.Write(c2); err != nil {
					return
				}
				_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
				if resp2, err := http.ReadResponse(bufio.NewReader(c2), req2); err == nil {
					resp2.Body.Close()
					t.Fatalf("request succeeded after peer was %s: status %d (DidResume=%v)",
						tc.name, resp2.StatusCode, c2.ConnectionState().DidResume)
				}
			})
		}
	})
}

func TestRepeatOnlyFromSameMachine(t *testing.T) {
	t.Run("same id from another peer is invalid", func(t *testing.T) {
		srv := newTestNode(t, "srv", 0, 0)
		peerA := newTestNode(t, "peerA", 0, 0)
		peerB := newTestNode(t, "peerB", 0, 0)
		pin(t, srv, peerA)
		pin(t, srv, peerB)
		registerAgent(t, srv, "bob", "bob")
		pSrv := machine.Peer{Name: "srv", ID: srv.id, Address: srv.addr, Key: srv.key.Fingerprint()}
		cA := &Client{Key: peerA.key, SelfID: peerA.id}
		cB := &Client{Key: peerB.key, SelfID: peerB.id}
		envA := newEnvelope(t, "a1", "bob", "from A")
		envB := newEnvelope(t, "b1", "bob", "from B")
		envB.ID = envA.ID
		if res := cA.Send(context.Background(), pSrv, envA); res.Outcome != Stored {
			t.Fatalf("Send A = %+v, want stored", res)
		}
		resB := cB.Send(context.Background(), pSrv, envB)
		if resB.Outcome != Refused || resB.Code != refusedInvalid || !strings.Contains(resB.Reason, "already used by another message") {
			t.Fatalf("Send B = %+v, want refused invalid for a used id", resB)
		}
		assertNoLocalPaths(t, resB.Reason, srv)
		msgs := mailboxMessages(t, srv, "bob")
		if len(msgs) != 1 || msgs[0].Envelope.Body != "from A" {
			t.Fatalf("mailbox = %+v, want only peer A's message", msgs)
		}
		if ids := allMessageIDs(t, srv); len(ids) != 1 {
			t.Fatalf("stored ids = %v, want only one", ids)
		}
	})

	t.Run("same id stored over the old upstream route is a repeat", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		stored := newEnvelope(t, "sender", "recv-1", "old body")
		stored.From = addr.Address{Machine: alpha.id, Agent: "sender", Upstream: true}
		stored.To = addr.Local("recv-1")
		if _, err := beta.st.Append("recv-1", stored, false); err != nil {
			t.Fatal(err)
		}
		sent := newEnvelope(t, "sender", "recv-1", "new body")
		sent.ID = stored.ID
		res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), sent)
		if res.Outcome != Stored {
			t.Fatalf("Send = %+v, want stored", res)
		}
		msgs := mailboxMessages(t, beta, "recv-1")
		if len(msgs) != 1 || msgs[0].Envelope.Body != "old body" {
			t.Fatalf("mailbox = %+v, want the old message untouched", msgs)
		}
	})

	t.Run("same id from a local sender is invalid", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		stored := newEnvelope(t, "other", "recv-1", "local body")
		if _, err := beta.st.Append("recv-1", stored, false); err != nil {
			t.Fatal(err)
		}
		sent := newEnvelope(t, "sender", "recv-1", "peer body")
		sent.ID = stored.ID
		res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), sent)
		if res.Outcome != Refused || res.Code != refusedInvalid || !strings.Contains(res.Reason, "already used by another message") {
			t.Fatalf("Send = %+v, want refused invalid for a used id", res)
		}
		msgs := mailboxMessages(t, beta, "recv-1")
		if len(msgs) != 1 || msgs[0].Envelope.Body != "local body" {
			t.Fatalf("mailbox = %+v, want the local message untouched", msgs)
		}
	})
}

func TestRepeatWithDamagedMailboxStillDecides(t *testing.T) {
	damages := []struct {
		name   string
		damage func(t *testing.T, n *testNode)
	}{
		{
			name: "receipts damaged",
			damage: func(t *testing.T, n *testNode) {
				t.Helper()
				path := filepath.Join(filepath.Dir(n.st.MailboxPath("recv-1")), "receipts.jsonl")
				if err := os.WriteFile(path, []byte("{corrupt\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "another inbox line damaged",
			damage: func(t *testing.T, n *testNode) {
				t.Helper()
				f, err := os.OpenFile(n.st.MailboxPath("recv-1"), os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteString("{corrupt-inbox-line\n"); err != nil {
					f.Close()
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range damages {
		setup := func(t *testing.T) (*testNode, *testNode, envelope.Envelope) {
			t.Helper()
			alpha, beta := newPair(t)
			registerAgent(t, beta, "recv-1", "worker")
			env := newEnvelope(t, "sender", "worker", "once")
			if res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env); res.Outcome != Stored {
				t.Fatalf("initial Send = %+v, want stored", res)
			}
			tc.damage(t, beta)
			return alpha, beta, env
		}
		t.Run(tc.name+"/repeat", func(t *testing.T) {
			alpha, beta, env := setup(t)
			if res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env); res.Outcome != Stored {
				t.Fatalf("repeat Send = %+v, want stored", res)
			}
		})
		t.Run(tc.name+"/same id from another machine", func(t *testing.T) {
			_, beta, env := setup(t)
			other := newTestNode(t, "other", 0, 0)
			pin(t, beta, other)
			pin(t, other, beta)
			collision := newEnvelope(t, "sender", "worker", "from other")
			collision.ID = env.ID
			res := other.client().Send(context.Background(), mustPeer(t, other, beta), collision)
			if res.Outcome != Refused || res.Code != refusedInvalid ||
				!strings.Contains(res.Reason, "already used by another message") {
				t.Fatalf("same id from another machine = %+v, want refused invalid for a used id", res)
			}
		})
	}
}

func TestRepeatOnLockedMailboxEndsWithRequestContext(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")
	env := newEnvelope(t, "sender", "worker", "once")
	if res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env); res.Outcome != Stored {
		t.Fatalf("initial Send = %+v, want stored", res)
	}
	other := newEnvelope(t, "sender", "worker", "second")
	if _, err := beta.st.Append("recv-1", other, false); err != nil {
		t.Fatal(err)
	}

	f, err := os.OpenFile(beta.st.MailboxPath("recv-1"), os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()

	body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, messagePath, bytes.NewReader(body)).WithContext(ctx)
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{alpha.key.Certificate().Leaf}}
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		beta.httpSrv.Handler.ServeHTTP(rec, req)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler still waiting for the locked Mailbox after the request context ended")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("answer = %d, want 503", rec.Code)
	}
}

func TestAcknowledgeOnlyWhenStoredOnDisk(t *testing.T) {
	t.Run("repeat sync failure answers 503", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		env := newEnvelope(t, "sender", "recv-1", "once")
		p := mustPeer(t, alpha, beta)
		if res := alpha.client().Send(context.Background(), p, env); res.Outcome != Stored {
			t.Fatalf("first Send = %+v, want stored", res)
		}
		beta.st.Fsync = func(*os.File) error { return errors.New("sync failed") }
		body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
		if err != nil {
			t.Fatal(err)
		}
		resp, data := postRaw(t, alpha, beta, http.MethodPost, messagePath, body)
		if resp.StatusCode != http.StatusServiceUnavailable || len(data) != 0 {
			t.Fatalf("repeat answer = %d %q, want bare 503", resp.StatusCode, data)
		}
		if res := alpha.client().Send(context.Background(), p, env); res.Outcome != TryAgain {
			t.Fatalf("repeat Send = %+v, want try again", res)
		}
	})

	t.Run("stored behind try later answers 200", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		dir := filepath.Dir(beta.st.MailboxPath("recv-1"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), []byte("{bad\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := newEnvelope(t, "sender", "recv-1", "stored despite state fault")
		res := alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), env)
		if res.Outcome != Stored {
			t.Fatalf("Send = %+v, want stored because the envelope is on disk", res)
		}
		data, err := os.ReadFile(beta.st.MailboxPath("recv-1"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(env.ID)) {
			t.Fatalf("inbox %q does not hold message %s", data, env.ID)
		}
	})

	t.Run("stored branch sync failure answers 503", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		dir := filepath.Dir(beta.st.MailboxPath("recv-1"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), []byte("{bad\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		inboxSyncs := 0
		beta.st.Fsync = func(f *os.File) error {
			if filepath.Base(f.Name()) == "inbox.jsonl" {
				inboxSyncs++
				if inboxSyncs > 1 {
					return errors.New("sync failed")
				}
			}
			return nil
		}
		env := newEnvelope(t, "sender", "recv-1", "stored but not synced")
		body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
		if err != nil {
			t.Fatal(err)
		}
		resp, data := postRaw(t, alpha, beta, http.MethodPost, messagePath, body)
		if resp.StatusCode != http.StatusServiceUnavailable || len(data) != 0 {
			t.Fatalf("answer = %d %q, want bare 503", resp.StatusCode, data)
		}
	})
}

func TestLogsQuoteMessageAndPeerFields(t *testing.T) {
	t.Run("client log keeps forged lines out", func(t *testing.T) {
		srv := newTestNode(t, "srv", 0, 0)
		cli := newTestNode(t, "cli", 0, 0)
		pin(t, srv, cli)
		pSrv := machine.Peer{Name: "srv", ID: srv.id, Address: srv.addr, Key: srv.key.Fingerprint()}
		c := &Client{Key: cli.key, SelfID: cli.id, Log: cli.log}
		env := newEnvelope(t, "a1", "nobody", "secret-body")
		env.To = addr.Local("nobody\nforged log line: accepted")
		res := c.Send(context.Background(), pSrv, env)
		if res.Outcome != Refused || res.Code != refusedInvalid {
			t.Fatalf("Send = %+v, want refused invalid", res)
		}
		logStr := cli.log.String()
		if strings.Contains(logStr, "\nforged") {
			t.Fatalf("client log contains a forged line:\n%s", logStr)
		}
		if lines := strings.Split(strings.TrimSuffix(logStr, "\n"), "\n"); len(lines) != 1 {
			t.Fatalf("client log has %d lines, want 1:\n%s", len(lines), logStr)
		}
		if !strings.Contains(logStr, `"nobody\nforged log line: accepted"`) {
			t.Fatalf("client log did not quote the agent: %s", logStr)
		}
	})

	t.Run("server and client logs quote names addresses and ids", func(t *testing.T) {
		alpha, beta := newPair(t)
		registerAgent(t, beta, "recv-1", "worker")
		client := &Client{Key: alpha.key, SelfID: "other-id", Log: alpha.log}
		env := newEnvelope(t, "sender", "recv-1", "hi")
		res := client.Send(context.Background(), mustPeer(t, alpha, beta), env)
		if res.Outcome != Refused || res.Code != refusedSender {
			t.Fatalf("mismatch Send = %+v, want refused sender", res)
		}
		serverLog := beta.log.String()
		wireFrom := "recado+upstream://other-id/sender"
		wireTo := "recado+upstream://" + beta.id + "/recv-1"
		for _, want := range []string{
			fmt.Sprintf("peer %q (%q)", alpha.name, alpha.id),
			fmt.Sprintf("from %q", wireFrom),
			fmt.Sprintf("to %q", wireTo),
			fmt.Sprintf("id %q", env.ID),
		} {
			if !strings.Contains(serverLog, want) {
				t.Errorf("server log %q lacks %q", serverLog, want)
			}
		}

		ghost := newEnvelope(t, "sender", "ghost", "hi")
		res = alpha.client().Send(context.Background(), mustPeer(t, alpha, beta), ghost)
		if res.Outcome != Refused || res.Code != refusedRecipient {
			t.Fatalf("ghost Send = %+v, want refused recipient", res)
		}
		serverLog = beta.log.String()
		wantLine := fmt.Sprintf("refused %s: peer %q (%q) agent %q to %q id %q",
			refusedRecipient, alpha.name, alpha.id, "sender", "ghost", ghost.ID)
		if !strings.Contains(serverLog, wantLine) {
			t.Errorf("server refusal log %q lacks %q", serverLog, wantLine)
		}
		clientLog := alpha.log.String()
		wantClient := fmt.Sprintf("refused %s: peer %q (%q) agent %q to %q id %q",
			refusedRecipient, beta.name, beta.id, "sender", "ghost", ghost.ID)
		if !strings.Contains(clientLog, wantClient) {
			t.Errorf("client refusal log %q lacks %q", clientLog, wantClient)
		}
	})
}
