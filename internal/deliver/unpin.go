package deliver

import (
	"errors"
	"fmt"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
)

// MoveHeldToOutbox hands everything held for the machine peerID to the Outbox,
// oldest first, then runs then. No send can save a message for the Peer in
// between, and nothing leaves the held queue unless both succeed. A move that is
// cut short leaves the messages held, and doing it again appends repeats, which
// the other machine drops. The caller holds the Peer's sender lock.
func (s *Service) MoveHeldToOutbox(peerID string, then func() error) (moved int, err error) {
	return s.Store.EmptyHeld(peerID, func(held []store.HeldMessage) error {
		envs := make([]envelope.Envelope, len(held))
		for i, m := range held {
			envs[i] = m.Envelope
			envs[i].To = upstreamAddress(peerID, envs[i].To)
		}
		if len(envs) > 0 {
			if err := s.Store.AppendOutboxAll(envs); err != nil {
				return err
			}
		}
		return then()
	})
}

var errMoreHeld = errors.New("more messages are held")

// MoveHeldToCommand delivers everything held for p over the command prefix of
// the machine with its name, oldest first, then runs then with nothing held. A
// message leaves the queue once the machine has it or refused it; on any other
// failure it and those after it stay. The caller holds p's sender lock.
func (s *Service) MoveHeldToCommand(p machine.Peer, then func() error) (moved int, err error) {
	unreadable := map[string]bool{}
	for {
		head, _, err := s.Store.NextHeld(p.ID, "", unreadable)
		if err != nil {
			return moved, err
		}
		if head == nil {
			_, err := s.Store.EmptyHeld(p.ID, func(held []store.HeldMessage) error {
				if len(held) > 0 {
					return errMoreHeld
				}
				return then()
			})
			if errors.Is(err, errMoreHeld) {
				clear(unreadable)
				continue
			}
			return moved, err
		}
		if err := s.moveToCommand(p, head.Envelope); err != nil {
			return moved, err
		}
		moved++
	}
}

func (s *Service) moveToCommand(p machine.Peer, env envelope.Envelope) error {
	to := addr.Address{Machine: p.Name, Agent: env.To.Agent}
	wire := env
	wire.To = to
	_, err := s.deliverRemote(wire, env.From, to)
	switch {
	case err == nil:
		_, _, err = s.Store.ResolveHeld(p.ID, env.ID, store.HeldStored, "")
	case errors.Is(err, remote.ErrRemoteUsage):
		reason := oneLine(err.Error())
		_, _, err = s.Store.ResolveHeldNotify(p.ID, env.ID, store.HeldRefused, reason, func() {
			s.notifyUndeliverable(env, p.Name, fmt.Sprintf("refused by machine %q: %s", p.Name, reason))
		})
	}
	return err
}
