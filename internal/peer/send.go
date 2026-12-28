package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

// Sender returns a deliver.PeerSender that sends with this machine's key.
func Sender(machines *machine.Registry) deliver.PeerSender {
	send := SenderContext(machines)
	return func(p machine.Peer, env envelope.Envelope) deliver.PeerResult {
		return send(context.Background(), p, env)
	}
}

// SenderContext returns a deliver.PeerSenderContext that sends with this
// machine's key, bounded by ctx.
func SenderContext(machines *machine.Registry) deliver.PeerSenderContext {
	return func(ctx context.Context, p machine.Peer, env envelope.Envelope) deliver.PeerResult {
		key, err := Load(machines.Path)
		if err != nil {
			return deliver.PeerResult{Outcome: deliver.PeerNotSent, Err: fmt.Errorf("load this machine's key: %w", err)}
		}
		self, err := machines.SelfID()
		if err != nil {
			return deliver.PeerResult{Outcome: deliver.PeerNotSent, Err: fmt.Errorf("read this machine's id: %w", err)}
		}
		res := (&Client{Key: key, SelfID: self}).Send(ctx, p, env)
		switch res.Outcome {
		case Stored:
			return deliver.PeerResult{Outcome: deliver.PeerStored}
		case Refused:
			return deliver.PeerResult{Outcome: deliver.PeerRefused, Code: res.Code, Reason: res.Reason}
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

// Check refuses an envelope that cannot be sent to p because it is over the
// Peer's size limit, before anything is written to disk.
func Check(machines *machine.Registry) deliver.PeerChecker {
	return func(p machine.Peer, env envelope.Envelope) error {
		self, err := machines.SelfID()
		if err != nil {
			return nil
		}
		wire := wireEnvelope(env, self, p.ID)
		body, err := json.Marshal(wire)
		if err != nil {
			return fmt.Errorf("encode envelope: %w", err)
		}
		if len(body) > MaxEnvelopeBytes {
			return fmt.Errorf("message is over the %d byte limit", MaxEnvelopeBytes)
		}
		return nil
	}
}
