package peer

import (
	"context"
	"net/http"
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
