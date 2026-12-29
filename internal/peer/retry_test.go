package peer

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
)

type swallowedResponse struct {
	header http.Header
}

func (w *swallowedResponse) Header() http.Header         { return w.header }
func (w *swallowedResponse) WriteHeader(int)             {}
func (w *swallowedResponse) Write(p []byte) (int, error) { return len(p), nil }
func (w *swallowedResponse) Flush()                      {}

func TestSendTreats503AfterStoreAsUncertain(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failAll   bool
		want      Outcome
		ambiguous bool
	}{
		{name: "503 once then acked", want: Stored},
		{name: "503 twice", failAll: true, want: TryAgain, ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alpha, beta := newPair(t)
			registerAgent(t, beta, "recv-1", "worker")
			dir := filepath.Dir(beta.st.MailboxPath("recv-1"))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "receipts.jsonl"), []byte("{bad\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var inboxSyncs atomic.Int32
			beta.st.Fsync = func(f *os.File) error {
				if filepath.Base(f.Name()) != "inbox.jsonl" {
					return nil
				}
				n := inboxSyncs.Add(1)
				if n > 1 && (tc.failAll || n == 2) {
					return errors.New("sync failed")
				}
				return nil
			}
			service := &deliver.Service{
				Store:     beta.st,
				Harnesses: harness.Set{&harness.Fake{Dir: t.TempDir()}},
				Machines:  beta.reg,
			}
			real := &Server{Service: service, Machines: beta.reg, Key: beta.key}
			var attempts atomic.Int32
			fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				real.ServeHTTP(w, r)
			})
			p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
			env := newEnvelope(t, "sender", "recv-1", "stored then 503")
			res := alpha.client().Send(context.Background(), p, env)
			if res.Outcome != tc.want {
				t.Fatalf("Send = %+v, want outcome %v", res, tc.want)
			}
			if res.Ambiguous != tc.ambiguous {
				t.Errorf("Send Ambiguous = %t, want %t", res.Ambiguous, tc.ambiguous)
			}
			if tc.want == TryAgain && res.Err == nil {
				t.Error("Send error = nil, want the cause")
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("attempts = %d, want 2", got)
			}
			data, err := os.ReadFile(beta.st.MailboxPath("recv-1"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(data), env.ID); got != 1 {
				t.Fatalf("inbox holds message %s %d times, want once: %s", env.ID, got, data)
			}
		})
	}
}

func TestSendTreats200WithoutIDAsLostAnswer(t *testing.T) {
	variants := []struct {
		name string
		bad  func(http.ResponseWriter)
	}{
		{
			name: "empty body",
			bad: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
			},
		},
		{
			name: "cut short",
			bad: func(w http.ResponseWriter) {
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":`))
				w.(http.Flusher).Flush()
			},
		},
		{
			name: "another id",
			bad: func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"id":"01OTHERID00000000000000000"}`))
			},
		},
		{
			name: "too long",
			bad: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("x", maxResponseBytes+1)))
			},
		},
	}
	for _, variant := range variants {
		for _, tc := range []struct {
			name      string
			failAll   bool
			want      Outcome
			ambiguous bool
		}{
			{name: "retry succeeds", want: Stored},
			{name: "retry also without id", failAll: true, want: TryAgain, ambiguous: true},
		} {
			t.Run(variant.name+"/"+tc.name, func(t *testing.T) {
				alpha, beta := newPair(t)
				registerAgent(t, beta, "recv-1", "worker")
				service := &deliver.Service{
					Store:     beta.st,
					Harnesses: harness.Set{&harness.Fake{Dir: t.TempDir()}},
					Machines:  beta.reg,
				}
				real := &Server{Service: service, Machines: beta.reg, Key: beta.key}
				var attempts atomic.Int32
				fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
					n := attempts.Add(1)
					if tc.failAll || n == 1 {
						real.ServeHTTP(&swallowedResponse{header: make(http.Header)}, r)
						variant.bad(w)
						return
					}
					real.ServeHTTP(w, r)
				})
				p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
				env := newEnvelope(t, "sender", "recv-1", "hello")
				res := alpha.client().Send(context.Background(), p, env)
				if res.Outcome != tc.want {
					t.Fatalf("Send = %+v, want outcome %v", res, tc.want)
				}
				if res.Ambiguous != tc.ambiguous {
					t.Errorf("Send Ambiguous = %t, want %t", res.Ambiguous, tc.ambiguous)
				}
				if tc.want == TryAgain && res.Err == nil {
					t.Error("Send error = nil, want the cause")
				}
				if got := attempts.Load(); got != 2 {
					t.Errorf("attempts = %d, want 2", got)
				}
				msgs := mailboxMessages(t, beta, "recv-1")
				if len(msgs) != 1 || msgs[0].Envelope.ID != env.ID {
					t.Fatalf("mailbox = %+v, want the message stored once with id %s", msgs, env.ID)
				}
			})
		}
	}
}

func TestSendStaysUncertainWhenRetryIsDefinite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  string
		second string
	}{
		{name: "503 then 500", first: "503", second: "500"},
		{name: "503 then refused recipient", first: "503", second: "refused"},
		{name: "200 without id then refused recipient", first: "200", second: "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alpha, beta := newPair(t)
			var attempts atomic.Int32
			fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
				n := attempts.Add(1)
				if n == 1 {
					if tc.first == "503" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"id":"01OTHERID00000000000000000"}`))
					return
				}
				if tc.second == "500" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"refused":"recipient","reason":"unknown agent \"ghost\""}`))
			})
			p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
			env := newEnvelope(t, "sender", "ghost", "hello")
			res := alpha.client().Send(context.Background(), p, env)
			if res.Outcome != TryAgain || !res.Ambiguous || res.Err == nil {
				t.Fatalf("Send = %+v, want try again and ambiguous with a cause", res)
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("attempts = %d, want 2", got)
			}
		})
	}
}

func TestSendServerKeyRejectionIsNotSent(t *testing.T) {
	alpha := newTestNode(t, "alpha", 0, 0)
	beta := newTestNode(t, "beta", 0, 0)
	var rejects, handled atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	cfg := (&Server{Key: beta.key, Machines: beta.reg}).TLSConfig()
	verify := cfg.VerifyPeerCertificate
	cfg.VerifyPeerCertificate = func(raw [][]byte, chains [][]*x509.Certificate) error {
		err := verify(raw, chains)
		if err != nil {
			rejects.Add(1)
		}
		return err
	}
	srv.TLS = cfg
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	p := machine.Peer{Name: "beta", ID: beta.id, Address: srv.Listener.Addr().String(), Key: beta.key.Fingerprint()}
	for i := 0; i < 20; i++ {
		env := newEnvelope(t, "sender", "recv-1", "hello")
		res := alpha.client().Send(context.Background(), p, env)
		if res.Outcome != TryAgain || res.Ambiguous || !errors.Is(res.Err, ErrKey) {
			t.Fatalf("Send #%d = %+v, want a definite key failure", i+1, res)
		}
		if got := rejects.Load(); got != int32(i+1) {
			t.Fatalf("rejected handshakes after Send #%d = %d, want %d", i+1, got, i+1)
		}
	}
	if got := handled.Load(); got != 0 {
		t.Fatalf("handler ran %d times, want none", got)
	}
}

// rejectingPeer is a Peer at beta's key that rejects every client's key.
func rejectingPeer(t *testing.T, beta *testNode) machine.Peer {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = (&Server{Key: beta.key, Machines: beta.reg}).TLSConfig()
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return machine.Peer{Name: "beta", ID: beta.id, Address: srv.Listener.Addr().String(), Key: beta.key.Fingerprint()}
}

func TestSendForgetsAnEarlierAttemptsKeyRejection(t *testing.T) {
	alpha := newTestNode(t, "alpha", 0, 0)
	beta := newTestNode(t, "beta", 0, 0)
	p := rejectingPeer(t, beta)
	client := alpha.client()
	env := newEnvelope(t, "sender", "recv-1", "hello")
	if res := client.Send(context.Background(), p, env); !errors.Is(res.Err, ErrKey) {
		t.Fatalf("Send = %+v, want a key failure", res)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p.Address = ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	res := client.Send(context.Background(), p, env)
	if errors.Is(res.Err, ErrKey) || !errors.Is(res.Err, ErrUnreachable) {
		t.Fatalf("Send to a port nothing listens on = %v, want unreachable, not a key failure", res.Err)
	}
}

// The transport can report an error of its own for a connection whose read saw
// the rejection. Here the rejection is read before the request starts, which is
// then cancelled.
func TestSendReportsAKeyRejectionTheTransportDidNotReturn(t *testing.T) {
	alpha := newTestNode(t, "alpha", 0, 0)
	beta := newTestNode(t, "beta", 0, 0)
	p := rejectingPeer(t, beta)
	client := alpha.client()
	env := newEnvelope(t, "sender", "recv-1", "hello")
	for i := range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				_, _ = info.Conn.Read(make([]byte, 1))
				cancel()
			},
		})
		res := client.Send(ctx, p, env)
		cancel()
		if res.Ambiguous || !errors.Is(res.Err, ErrKey) {
			t.Fatalf("Send #%d = %+v, want a definite key failure", i+1, res)
		}
	}
}

func TestSendDroppedConnectionIsNotKeyFailure(t *testing.T) {
	alpha := newTestNode(t, "alpha", 0, 0)
	beta := newTestNode(t, "beta", 0, 0)
	var attempts atomic.Int32
	fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		panic(http.ErrAbortHandler)
	})
	p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
	res := alpha.client().Send(context.Background(), p, newEnvelope(t, "sender", "recv-1", "hello"))
	if res.Outcome != TryAgain || !res.Ambiguous {
		t.Fatalf("Send = %+v, want try again, uncertain", res)
	}
	if errors.Is(res.Err, ErrKey) || !errors.Is(res.Err, ErrUnreachable) {
		t.Fatalf("Send error = %v, want unreachable, not a key failure", res.Err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
}

func TestSendRetriesOnceWhenAnswerIsLost(t *testing.T) {
	for _, tc := range []struct {
		name      string
		drops     int
		want      Outcome
		ambiguous bool
	}{
		{name: "lost once", drops: 1, want: Stored},
		{name: "lost twice", drops: 2, want: TryAgain, ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alpha, beta := newPair(t)
			registerAgent(t, beta, "recv-1", "worker")
			service := &deliver.Service{
				Store:     beta.st,
				Harnesses: harness.Set{&harness.Fake{Dir: t.TempDir()}},
				Machines:  beta.reg,
			}
			real := &Server{Service: service, Machines: beta.reg, Key: beta.key}
			var attempts atomic.Int32
			fake := newFakeServer(t, beta.key, func(w http.ResponseWriter, r *http.Request) {
				if int(attempts.Add(1)) <= tc.drops {
					real.ServeHTTP(&swallowedResponse{header: make(http.Header)}, r)
					panic(http.ErrAbortHandler)
				}
				real.ServeHTTP(w, r)
			})
			p := machine.Peer{Name: "beta", ID: beta.id, Address: fake.addr, Key: beta.key.Fingerprint()}
			env := newEnvelope(t, "sender", "recv-1", "hello")
			res := alpha.client().Send(context.Background(), p, env)
			if res.Outcome != tc.want {
				t.Fatalf("Send = %+v, want outcome %v", res, tc.want)
			}
			if res.Ambiguous != tc.ambiguous {
				t.Errorf("Send Ambiguous = %t, want %t", res.Ambiguous, tc.ambiguous)
			}
			if tc.want == TryAgain && res.Err == nil {
				t.Error("Send error = nil, want the cause")
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("attempts = %d, want 2", got)
			}
			msgs := mailboxMessages(t, beta, "recv-1")
			if len(msgs) != 1 || msgs[0].Envelope.ID != env.ID {
				t.Fatalf("mailbox = %+v, want the message stored once with id %s", msgs, env.ID)
			}
		})
	}
}
