package peer

import (
	"context"
	"errors"
	"fmt"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

// Sender returns a deliver.PeerSender that sends with this machine's key.
func Sender(machines *machine.Registry) deliver.PeerSender {
	return func(p machine.Peer, env envelope.Envelope) deliver.PeerResult {
		key, err := Load(machines.Path)
		if err != nil {
			return deliver.PeerResult{Outcome: deliver.PeerNotSent, Err: fmt.Errorf("load this machine's key: %w", err)}
		}
		self, err := machines.SelfID()
		if err != nil {
			return deliver.PeerResult{Outcome: deliver.PeerNotSent, Err: fmt.Errorf("read this machine's id: %w", err)}
		}
		res := (&Client{Key: key, SelfID: self}).Send(context.Background(), p, env)
		switch res.Outcome {
		case Stored:
			return deliver.PeerResult{Outcome: deliver.PeerStored}
		case Refused:
			return deliver.PeerResult{Outcome: deliver.PeerRefused, Reason: res.Reason}
		default:
			if res.Ambiguous {
				return deliver.PeerResult{Outcome: deliver.PeerUncertain, Err: res.Err}
			}
			return deliver.PeerResult{
				Outcome:    deliver.PeerNotSent,
				Err:        res.Err,
				KeyFailure: errors.Is(res.Err, ErrKey),
			}
		}
	}
}
