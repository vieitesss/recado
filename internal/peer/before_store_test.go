package peer

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// flushRecorder records the response and checks that the busy mark is still
// held while the answer is written and flushed.
type flushRecorder struct {
	t        *testing.T
	released *atomic.Bool
	header   http.Header
	body     bytes.Buffer
	status   int
	flushed  bool
}

func (w *flushRecorder) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *flushRecorder) WriteHeader(status int) {
	if w.released.Load() {
		w.t.Errorf("busy mark released before the answer header was written")
	}
	w.status = status
}

func (w *flushRecorder) Write(p []byte) (int, error) {
	if w.released.Load() {
		w.t.Errorf("busy mark released before the answer body was written")
	}
	return w.body.Write(p)
}

func (w *flushRecorder) Flush() {
	if w.released.Load() {
		w.t.Errorf("busy mark released before the answer was flushed")
	}
	w.flushed = true
}

func TestBusyMarkHeldUntilAnswerIsFlushed(t *testing.T) {
	alpha, beta := newPair(t)
	registerAgent(t, beta, "recv-1", "worker")
	srv := beta.httpSrv.Handler.(*Server)
	var released atomic.Bool
	var releasedCount atomic.Int32
	srv.BeforeStore = func() (func(), error) {
		return func() {
			releasedCount.Add(1)
			released.Store(true)
		}, nil
	}
	t.Cleanup(func() { srv.BeforeStore = nil })

	cert, err := x509.ParseCertificate(alpha.key.Certificate().Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	env := newEnvelope(t, "sender", "recv-1", "held until the answer is flushed")
	body, err := json.Marshal(wireEnvelope(env, alpha.id, beta.id))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, messagePath, bytes.NewReader(body))
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	w := &flushRecorder{t: t, released: &released}
	srv.ServeHTTP(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", w.status, w.body.String())
	}
	if !w.flushed {
		t.Error("the answer was not flushed")
	}
	if !released.Load() {
		t.Fatal("the busy mark was not released after the answer was flushed")
	}
	if got := releasedCount.Load(); got != 1 {
		t.Errorf("busy mark released %d times, want once", got)
	}
}
