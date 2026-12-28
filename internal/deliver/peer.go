package deliver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vieitesss/recado/internal/addr"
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
	Code       string
	Reason     string
	Err        error
	KeyFailure bool
}

// PeerSender hands env to p and reports what became of it, having already
// retried once when it could not tell whether the Peer stored the message.
type PeerSender func(p machine.Peer, env envelope.Envelope) PeerResult

// PeerSenderContext is PeerSender with a context bounding the attempts.
type PeerSenderContext func(ctx context.Context, p machine.Peer, env envelope.Envelope) PeerResult

// PeerChecker reports whether env can be sent to p at all, before it is held.
type PeerChecker func(p machine.Peer, env envelope.Envelope) error

const defaultPeerSendWindow = 3 * time.Second

func (s *Service) peerSendWindow() time.Duration {
	if s.PeerSendWindow > 0 {
		return s.PeerSendWindow
	}
	return defaultPeerSendWindow
}

func (s *Service) sendPeer(ctx context.Context, p machine.Peer, env envelope.Envelope) PeerResult {
	if s.SendPeerContext != nil {
		return s.SendPeerContext(ctx, p, env)
	}
	return s.SendPeer(p, env)
}

func (s *Service) toPeer(env envelope.Envelope, p machine.Peer) (Result, error) {
	if !env.From.IsLocal() {
		return Result{}, fmt.Errorf("%w for peer send: %s", ErrNonLocalSender, env.From)
	}
	if s.SendPeer == nil && s.SendPeerContext == nil {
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
	if s.CheckPeer != nil {
		if err := s.CheckPeer(p, env); err != nil {
			return Result{}, fmt.Errorf("message was not sent: machine %q refused it: %s", p.Name, oneLine(err.Error()))
		}
	}
	if s.Warn != nil {
		s.Store.Warn = s.Warn
	}
	waiter, err := s.Store.RegisterHeldWaiter(p.ID, env.ID)
	if err != nil {
		return Result{}, fmt.Errorf("message was not saved for machine %q: %v", p.Name, err)
	}
	if err := s.Store.EnqueueHeld(p.ID, env, s.nowTime()); err != nil {
		waiter.Close()
		return Result{}, fmt.Errorf("message was not saved for machine %q: %v", p.Name, err)
	}
	defer waiter.Close()
	deadline := time.Now().Add(s.peerSendWindow())
	release, ok, err := s.Store.TryLockHeldSender(p.ID)
	if err != nil {
		return heldResult(p, env, fmt.Sprintf("the queue could not be locked: %v", err)), nil
	}
	if ok {
		defer release()
		return s.drainPeer(p, env, deadline, waiter)
	}
	for {
		res, found, err := s.Store.TakeHeldResult(p.ID, env.ID, waiter)
		if err != nil {
			return heldResult(p, env, fmt.Sprintf("could not read its outcome: %v", err)), nil
		}
		if found {
			return resultFromHeld(p, env, res)
		}
		release, ok, err := s.Store.TryLockHeldSender(p.ID)
		if err != nil {
			return heldResult(p, env, fmt.Sprintf("the queue could not be locked: %v", err)), nil
		}
		if ok {
			defer release()
			return s.drainPeer(p, env, deadline, waiter)
		}
		if time.Now().After(deadline) {
			report, err := s.Store.GiveUpHeldWait(p.ID, env.ID, waiter)
			if err != nil {
				return heldResult(p, env, fmt.Sprintf("could not read its state: %v", err)), nil
			}
			if report.HasResult {
				return resultFromHeld(p, env, report.Result)
			}
			if !report.OwnPresent {
				return Result{}, droppedError(p, "the message is no longer in the held queue")
			}
			reason := report.OwnLastError
			if reason == "" {
				reason = report.HeadLastError
			}
			if reason == "" {
				reason = "another send is still waiting for the machine"
			}
			return heldResult(p, env, reason), nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func resultFromHeld(p machine.Peer, env envelope.Envelope, res store.HeldResult) (Result, error) {
	switch res.Outcome {
	case store.HeldRefused:
		reason := oneLine(res.Reason)
		if reason == "" {
			reason = "refused by the Peer"
		}
		return Result{}, refusalError(p, env, reason)
	case store.HeldDropped:
		reason := oneLine(res.Reason)
		if reason == "" {
			reason = "the machine was removed"
		}
		return Result{}, droppedError(p, reason)
	default:
		return Result{Message: store.Message{Envelope: env, Short: strings.ToLower(env.ID), State: store.StateStored}}, nil
	}
}

func (s *Service) consumeOwnResult(peerID, id string, waiter *store.HeldWaiter) {
	_, _, _ = s.Store.TakeHeldResult(peerID, id, waiter)
}

func (s *Service) drainPeer(p machine.Peer, own envelope.Envelope, deadline time.Time, waiter *store.HeldWaiter) (Result, error) {
	res, found, err := s.Store.TakeHeldResult(p.ID, own.ID, waiter)
	if err != nil {
		return heldResult(p, own, fmt.Sprintf("could not read its outcome: %v", err)), nil
	}
	if found {
		return resultFromHeld(p, own, res)
	}
	for {
		if time.Now().After(deadline) {
			return s.heldResultFor(p, own, "timed out sending held messages"), nil
		}
		msgs, err := s.Store.HeldForPeer(p.ID)
		if err != nil {
			return heldResult(p, own, fmt.Sprintf("could not read its queue: %v", err)), nil
		}
		ownPresent := false
		for i := range msgs {
			if msgs[i].Envelope.ID == own.ID {
				ownPresent = true
				break
			}
		}
		if !ownPresent {
			res, found, err := s.Store.TakeHeldResult(p.ID, own.ID, waiter)
			if err != nil {
				return heldResult(p, own, fmt.Sprintf("could not read its outcome: %v", err)), nil
			}
			if found {
				return resultFromHeld(p, own, res)
			}
			return Result{}, droppedError(p, "the message is no longer in the held queue")
		}
		// The queue is oldest first, and our own message was appended last.
		head := &msgs[0]
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		res := s.sendPeer(ctx, p, head.Envelope)
		cancel()
		switch res.Outcome {
		case PeerStored:
			_, _, err := s.Store.ResolveHeld(p.ID, head.Envelope.ID, store.HeldStored, "")
			if err != nil {
				if s.Warn != nil {
					fmt.Fprintf(s.Warn, "warning: message %s was stored by machine %q, but its held entry could not be removed: %v\n", head.Envelope.ID, p.Name, err)
				}
				if head.Envelope.ID == own.ID {
					s.consumeOwnResult(p.ID, own.ID, waiter)
					return Result{Message: store.Message{Envelope: own, Short: strings.ToLower(own.ID), State: store.StateStored}}, nil
				}
				return heldResult(p, own, fmt.Sprintf("message %s was stored by machine %q, but its held entry could not be removed: %v", head.Envelope.ID, p.Name, err)), nil
			}
			if head.Envelope.ID == own.ID {
				s.consumeOwnResult(p.ID, own.ID, waiter)
				return Result{Message: store.Message{Envelope: own, Short: strings.ToLower(own.ID), State: store.StateStored}}, nil
			}
		case PeerRefused:
			reason := oneLine(res.Reason)
			if reason == "" {
				reason = "refused by the Peer"
			}
			var tell func()
			if head.Envelope.ID != own.ID {
				refusedEnv := head.Envelope
				refusedReason := reason
				tell = func() {
					s.notifyUndeliverable(refusedEnv, p.Name, fmt.Sprintf("refused by machine %q: %s", p.Name, refusedReason))
				}
			}
			_, _, err := s.Store.ResolveHeldNotify(p.ID, head.Envelope.ID, store.HeldRefused, reason, tell)
			if err != nil && s.Warn != nil {
				fmt.Fprintf(s.Warn, "warning: message %s was refused by machine %q, but its held entry could not be removed: %v\n", head.Envelope.ID, p.Name, err)
			}
			if head.Envelope.ID == own.ID {
				s.consumeOwnResult(p.ID, own.ID, waiter)
				return Result{}, refusalError(p, own, reason)
			}
			if err != nil {
				return heldResult(p, own, fmt.Sprintf("message %s was refused by machine %q, but its held entry could not be removed: %v", head.Envelope.ID, p.Name, err)), nil
			}
		default:
			reason := oneLine(peerFailureReason(res))
			_ = s.Store.UpdateHeldError(p.ID, head.Envelope.ID, reason, s.nowTime())
			if head.Envelope.ID != own.ID {
				_ = s.Store.UpdateHeldError(p.ID, own.ID, reason, s.nowTime())
			}
			if outcome, found, rerr := s.Store.TakeHeldResult(p.ID, own.ID, waiter); rerr == nil && found {
				return resultFromHeld(p, own, outcome)
			}
			return heldResult(p, own, reason), nil
		}
	}
}

func (s *Service) heldResultFor(p machine.Peer, own envelope.Envelope, fallback string) Result {
	msgs, err := s.Store.HeldForPeer(p.ID)
	if err == nil {
		for _, m := range msgs {
			if m.Envelope.ID == own.ID && m.LastError != "" {
				return heldResult(p, own, m.LastError)
			}
		}
		if len(msgs) > 0 && msgs[0].LastError != "" {
			return heldResult(p, own, msgs[0].LastError)
		}
	}
	return heldResult(p, own, fallback)
}

func peerFailureReason(res PeerResult) string {
	err := res.Err
	if err == nil {
		err = errors.New("peer delivery failed")
	}
	if res.KeyFailure {
		return fmt.Sprintf("%v; run recado machine add to pin the key again", err)
	}
	return err.Error()
}

func heldResult(p machine.Peer, env envelope.Envelope, reason string) Result {
	return Result{
		Message:     store.Message{Envelope: env, Short: strings.ToLower(env.ID), State: store.StateStored},
		Held:        true,
		HeldMachine: p.Name,
		HeldReason:  oneLine(reason),
	}
}

func refusalError(p machine.Peer, env envelope.Envelope, reason string) error {
	return fmt.Errorf("message was not sent: machine %q refused it: %s", p.Name, reason)
}

func droppedError(p machine.Peer, reason string) error {
	reason = oneLine(reason)
	if reason == "" {
		reason = "the message is no longer in the held queue"
	}
	return fmt.Errorf("message was dropped for machine %q: %s", p.Name, reason)
}

var (
	noticeMu     sync.Mutex
	noticeSentTo = map[string]bool{}
)

// NotifyUndeliverable delivers the same notice the Relay gives a sender whose
// message was refused or whose machine was removed. A message is noticed at
// most once per process.
func (s *Service) NotifyUndeliverable(env envelope.Envelope, machineName, reason string) {
	if !env.From.IsLocal() {
		return
	}
	noticeMu.Lock()
	if noticeSentTo[env.ID] {
		noticeMu.Unlock()
		return
	}
	noticeSentTo[env.ID] = true
	noticeMu.Unlock()
	reason = oneLine(reason)
	body := fmt.Sprintf("Message %s to %s is undeliverable: %s", env.ID, env.To, reason)
	notice, err := envelope.New(
		addr.Address{Machine: machineName, Agent: env.To.Agent},
		addr.Local(env.From.Agent),
		envelope.KindUndeliverable,
		body,
		nil,
	)
	if err != nil {
		return
	}
	notice.TS = s.nowTime().UTC().Truncate(time.Millisecond)
	_, _ = s.Send(notice, nil)
}

func (s *Service) notifyUndeliverable(env envelope.Envelope, machineName, reason string) {
	s.NotifyUndeliverable(env, machineName, reason)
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
