package deliver

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

// heldForBeta returns a fixture with one message held for the Peer beta, whose
// sends go to send, and beta as it was read.
func heldForBeta(t *testing.T, send PeerSenderContext) (*fixture, machine.Peer) {
	t.Helper()
	f := setup(t, false)
	f.svc.Machines = peerRegistry(t, "beta")
	f.svc.SendPeerContext = send
	enqueueHeld(t, f, 1)
	beta, err := f.svc.Machines.LookupPeer("beta")
	if err != nil {
		t.Fatal(err)
	}
	return f, beta
}

func stored(context.Context, machine.Peer, envelope.Envelope) PeerResult {
	return PeerResult{Outcome: PeerStored}
}

func TestSendHeldSendsNothingToANameThatIsNoLongerThatPeer(t *testing.T) {
	for name, change := range map[string]func(*machine.Registry, machine.Peer) error{
		"pinned again with another id": func(r *machine.Registry, p machine.Peer) error {
			p.ID = "beta2222"
			return r.SetPeer(p)
		},
		"removed": func(r *machine.Registry, p machine.Peer) error {
			return r.RemovePeer(p.Name)
		},
	} {
		t.Run(name, func(t *testing.T) {
			sends := 0
			f, beta := heldForBeta(t, func(context.Context, machine.Peer, envelope.Envelope) PeerResult {
				sends++
				return PeerResult{Outcome: PeerStored}
			})
			if err := change(f.svc.Machines, beta); err != nil {
				t.Fatal(err)
			}
			got, err := f.svc.SendHeld(context.Background(), beta, nil)
			if err != nil || !got.Busy || got.Sent != 0 || sends != 0 {
				t.Errorf("SendHeld = %+v, %v after %d sends; want busy and nothing sent", got, err, sends)
			}
			if n := len(heldIDs(t, f)); n != 1 {
				t.Errorf("%d messages held, want 1", n)
			}
		})
	}
}

func TestSendHeldHoldsBeforeWhileATakenMessageLeavesTheQueue(t *testing.T) {
	f, beta := heldForBeta(t, stored)
	var held []int // messages queued when before was taken and when let go
	got, err := f.svc.SendHeld(context.Background(), beta, func() (func(), error) {
		held = append(held, len(heldIDs(t, f)))
		return func() { held = append(held, len(heldIDs(t, f))) }, nil
	})
	if err != nil || got.Sent != 1 {
		t.Fatalf("SendHeld = %+v, %v; want the message sent", got, err)
	}
	if len(held) != 2 || held[0] != 1 || held[1] != 0 {
		t.Errorf("queued when taken and let go = %v, want [1 0]", held)
	}
}

func TestSendHeldKeepsTheMessageWhenBeforeFails(t *testing.T) {
	f, beta := heldForBeta(t, stored)
	refused := errors.New("no lock")
	got, err := f.svc.SendHeld(context.Background(), beta, func() (func(), error) { return nil, refused })
	if !errors.Is(err, refused) || got.Sent != 0 {
		t.Errorf("SendHeld = %+v, %v; want the error from before", got, err)
	}
	if n := len(heldIDs(t, f)); n != 1 {
		t.Errorf("%d messages held, want 1", n)
	}
}

func TestSendHeldIsNotCutOffByTheSendWindow(t *testing.T) {
	const window = 10 * time.Millisecond
	f, beta := heldForBeta(t, func(ctx context.Context, _ machine.Peer, _ envelope.Envelope) PeerResult {
		select {
		case <-ctx.Done():
			return PeerResult{Outcome: PeerNotSent, Err: ctx.Err()}
		case <-time.After(10 * window):
			return PeerResult{Outcome: PeerStored}
		}
	})
	f.svc.PeerSendWindow = window
	got, err := f.svc.SendHeld(context.Background(), beta, nil)
	if err != nil || got.Sent != 1 {
		t.Errorf("SendHeld = %+v, %v; want a try longer than the window to get through", got, err)
	}
}
