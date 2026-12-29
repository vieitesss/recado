package deliver

import (
	"context"
	"fmt"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// removalPoll is how often a send in progress looks for its Peer being removed.
const removalPoll = 50 * time.Millisecond

// HeldSend is what SendHeld came to.
type HeldSend struct {
	Sent   int         // messages that left the queue
	Busy   bool        // nothing was tried: another process is sending or removing
	Failed *PeerResult // the oldest message left was not taken
}

// settling is called around taking a message out of its queue.
type settling func() (release func(), err error)

// SendHeld sends the messages held for p, oldest first, until none is left or
// one is not taken. It gives up when ctx ends or p is being removed. before, when
// not nil, is held while a taken message leaves the queue.
func (s *Service) SendHeld(ctx context.Context, p machine.Peer, before func() (func(), error)) (HeldSend, error) {
	var out HeldSend
	if s.Store.HeldRemoval(p.ID) {
		out.Busy = true
		return out, nil
	}
	release, ok, err := s.Store.TryLockHeldSender(p.ID)
	if err != nil || !ok {
		out.Busy = err == nil
		return out, err
	}
	defer release()
	// The Peer may have been removed or pinned again since it was read.
	current, err := s.Machines.LookupPeer(p.Name)
	if err != nil || current.ID != p.ID {
		out.Busy = true
		return out, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.cancelOnRemoval(ctx, p.ID, cancel)
	unreadable := map[string]bool{}
	for ctx.Err() == nil {
		head, _, err := s.Store.NextHeld(p.ID, "", unreadable)
		if err != nil {
			return out, err
		}
		if head == nil {
			if len(unreadable) > 0 {
				return out, fmt.Errorf("a held message for machine %q could not be read", p.Name)
			}
			return out, nil
		}
		res := s.sendPeer(ctx, current, head.Envelope)
		switch res.Outcome {
		case PeerStored, PeerRefused:
			if err := s.settleHeld(current, head.Envelope, res, true, before); err != nil {
				return out, fmt.Errorf("message %s was taken by machine %q, but its held entry could not be removed: %w", head.Envelope.ID, p.Name, err)
			}
			out.Sent++
		default:
			if ctx.Err() != nil {
				return out, nil
			}
			_ = s.Store.UpdateHeldError(p.ID, head.Envelope.ID, oneLine(peerFailureReason(res)), s.nowTime())
			out.Failed = &res
			return out, nil
		}
	}
	return out, nil
}

func (s *Service) cancelOnRemoval(ctx context.Context, peerID string, cancel context.CancelFunc) {
	ticker := time.NewTicker(removalPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.Store.HeldRemoval(peerID) {
				cancel()
				return
			}
		}
	}
}

// settleHeld takes env out of p's queue once p stored or refused it. A command
// still waiting for it gets the outcome; otherwise, with tell, the sender of a
// refused message gets a notice first.
func (s *Service) settleHeld(p machine.Peer, env envelope.Envelope, res PeerResult, tell bool, before settling) error {
	s.NoteReached(p.ID, store.Sent)
	if before != nil {
		release, err := before()
		if err != nil {
			return err
		}
		defer release()
	}
	if res.Outcome == PeerStored {
		_, _, err := s.Store.ResolveHeld(p.ID, env.ID, store.HeldStored, "")
		return err
	}
	reason := refusedReason(res)
	var notify func()
	if tell {
		notify = func() {
			s.notifyUndeliverable(env, p.Name, fmt.Sprintf("refused by machine %q: %s", p.Name, reason))
		}
	}
	_, _, err := s.Store.ResolveHeldNotify(p.ID, env.ID, store.HeldRefused, reason, notify)
	return err
}

func refusedReason(res PeerResult) string {
	if reason := oneLine(res.Reason); reason != "" {
		return reason
	}
	return "refused by the Peer"
}
