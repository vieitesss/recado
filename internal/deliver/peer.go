package deliver

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// PeerOutcome is what handing one envelope to a Peer came to.
type PeerOutcome int

const (
	PeerStored    PeerOutcome = iota
	PeerRefused               // final: the Peer rejected the message
	PeerNotSent               // definite: the Peer did not store the message
	PeerUncertain             // the connection broke after the request was sent
)

// PeerResult is what a PeerSender reports. Reason is set for PeerRefused, Err
// for PeerNotSent and PeerUncertain, and KeyFailure marks a wrong or unknown
// key.
type PeerResult struct {
	Outcome    PeerOutcome
	Reason     string
	Err        error
	KeyFailure bool
}

// PeerSender hands env to p and reports what became of it, having already
// retried once when it could not tell whether the Peer stored the message.
type PeerSender func(p machine.Peer, env envelope.Envelope) PeerResult

func (s *Service) toPeer(env envelope.Envelope, p machine.Peer) (Result, error) {
	if !env.From.IsLocal() {
		return Result{}, fmt.Errorf("%w for peer send: %s", ErrNonLocalSender, env.From)
	}
	if s.SendPeer == nil {
		return Result{}, fmt.Errorf("message was not sent to machine %q: peer delivery is not configured", p.Name)
	}
	if len(env.Attachments) > 0 {
		// Only the bytes travel; the sender's local path stays local.
		wire := make([]envelope.Attachment, len(env.Attachments))
		for i, a := range env.Attachments {
			wire[i] = envelope.Attachment{Name: a.Name, Data: a.Data}
		}
		env.Attachments = wire
	}
	res := s.SendPeer(p, env)
	switch res.Outcome {
	case PeerStored:
		return Result{Message: store.Message{Envelope: env, Short: strings.ToLower(env.ID), State: store.StateStored}}, nil
	case PeerRefused:
		reason := oneLine(res.Reason)
		if reason == "" {
			reason = "refused by the Peer"
		}
		return Result{}, fmt.Errorf("message was not sent: machine %q refused it: %s", p.Name, reason)
	case PeerUncertain:
		return Result{}, fmt.Errorf("cannot tell whether machine %q stored message %s: %v", p.Name, env.ID, res.Err)
	}
	err := res.Err
	if err == nil {
		err = errors.New("peer delivery failed")
	}
	if res.KeyFailure {
		return Result{}, fmt.Errorf("message was not sent to machine %q: %v; run recado machine add to pin the key again", p.Name, err)
	}
	return Result{}, fmt.Errorf("message was not sent to machine %q: %v", p.Name, err)
}

func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
