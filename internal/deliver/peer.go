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

// PeerResult is what a PeerSenderContext reports. Reason is set for
// PeerRefused, Err for PeerNotSent and PeerUncertain, and KeyFailure marks a
// wrong or unknown key.
type PeerResult struct {
	Outcome    PeerOutcome
	Code       string
	Reason     string
	Err        error
	KeyFailure bool
}

// PeerSenderContext hands env to p and reports what became of it, having
// already retried once when it could not tell whether the Peer stored the
// message. ctx bounds the attempts.
type PeerSenderContext func(ctx context.Context, p machine.Peer, env envelope.Envelope) PeerResult

// PeerChecker reports whether env can be sent to p at all, before it is held.
type PeerChecker func(p machine.Peer, env envelope.Envelope) error

const defaultPeerSendWindow = 3 * time.Second

// errUnpinned means the Peer was unpinned after the route was chosen and before
// the message was saved for it.
var errUnpinned = errors.New("the machine is no longer a Peer")

func (s *Service) peerSendWindow() time.Duration {
	if s.PeerSendWindow > 0 {
		return s.PeerSendWindow
	}
	return defaultPeerSendWindow
}

func (s *Service) sendPeer(ctx context.Context, p machine.Peer, env envelope.Envelope) PeerResult {
	return s.SendPeerContext(ctx, p, env)
}

func (s *Service) toPeer(env envelope.Envelope, p machine.Peer) (result Result, err error) {
	// Registered first, so that it runs once the lock to send is free.
	defer func() {
		if result.Held && s.OnHeld != nil {
			s.OnHeld()
		}
	}()
	if !env.From.IsLocal() {
		return Result{}, fmt.Errorf("%w for peer send: %s", ErrNonLocalSender, env.From)
	}
	if s.SendPeerContext == nil {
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
	// Unpinning empties the queue and drops the pin under the queue's lock, so
	// this check leaves nothing held for a machine that is no longer a Peer.
	pinned := func() error {
		current, err := s.Machines.LookupPeer(p.Name)
		if errors.Is(err, machine.ErrUnknownPeer) || (err == nil && current.ID != p.ID) {
			return errUnpinned
		}
		return err
	}
	if err := s.Store.EnqueueHeldIf(p.ID, env, s.nowTime(), pinned); err != nil {
		waiter.Close()
		if errors.Is(err, errUnpinned) {
			return Result{}, err
		}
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
			return s.stillHeld(p, env, waiter, "", "another send is still waiting for the machine")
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
	unreadable := map[string]bool{}
	for {
		if time.Now().After(deadline) {
			return s.stillHeld(p, own, waiter, "", "timed out sending held messages")
		}
		head, ownPresent, err := s.Store.NextHeld(p.ID, own.ID, unreadable)
		if err != nil {
			return heldResult(p, own, fmt.Sprintf("could not read its queue: %v", err)), nil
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
		if head == nil {
			return s.stillHeld(p, own, waiter, "the held message could not be read", "")
		}
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		res := s.sendPeer(ctx, p, head.Envelope)
		cancel()
		switch res.Outcome {
		case PeerStored:
			err := s.settleHeld(p, head.Envelope, res, false, nil)
			if err != nil {
				if s.Warn != nil {
					fmt.Fprintf(s.Warn, "warning: message %s was stored by machine %q, but its held entry could not be removed: %v\n", head.Envelope.ID, p.Name, err)
				}
				if head.Envelope.ID == own.ID {
					s.consumeOwnResult(p.ID, own.ID, waiter)
					return Result{Message: store.Message{Envelope: own, Short: strings.ToLower(own.ID), State: store.StateStored}}, nil
				}
				return s.stillHeld(p, own, waiter, fmt.Sprintf("message %s was stored by machine %q, but its held entry could not be removed: %v", head.Envelope.ID, p.Name, err), "")
			}
			if head.Envelope.ID == own.ID {
				s.consumeOwnResult(p.ID, own.ID, waiter)
				return Result{Message: store.Message{Envelope: own, Short: strings.ToLower(own.ID), State: store.StateStored}}, nil
			}
		case PeerRefused:
			err := s.settleHeld(p, head.Envelope, res, head.Envelope.ID != own.ID, nil)
			if err != nil && s.Warn != nil {
				fmt.Fprintf(s.Warn, "warning: message %s was refused by machine %q, but its held entry could not be removed: %v\n", head.Envelope.ID, p.Name, err)
			}
			if head.Envelope.ID == own.ID {
				s.consumeOwnResult(p.ID, own.ID, waiter)
				return Result{}, refusalError(p, own, refusedReason(res))
			}
			if err != nil {
				return s.stillHeld(p, own, waiter, fmt.Sprintf("message %s was refused by machine %q, but its held entry could not be removed: %v", head.Envelope.ID, p.Name, err), "")
			}
		default:
			reason := oneLine(peerFailureReason(res))
			_ = s.Store.UpdateHeldError(p.ID, head.Envelope.ID, reason, s.nowTime())
			if head.Envelope.ID != own.ID {
				_ = s.Store.UpdateHeldError(p.ID, own.ID, reason, s.nowTime())
			}
			return s.stillHeld(p, own, waiter, reason, "")
		}
	}
}

// stillHeld ends the wait of a command whose message was not taken. It closes
// the waiter under the queue's lock, so that no outcome is written for a command
// that will not read it. Without a reason it gives the message's last error,
// else the head's, else fallback.
func (s *Service) stillHeld(p machine.Peer, own envelope.Envelope, waiter *store.HeldWaiter, reason, fallback string) (Result, error) {
	report, err := s.Store.GiveUpHeldWait(p.ID, own.ID, waiter)
	if err != nil {
		return heldResult(p, own, fmt.Sprintf("could not read its state: %v", err)), nil
	}
	if report.HasResult {
		return resultFromHeld(p, own, report.Result)
	}
	if !report.OwnPresent {
		return Result{}, droppedError(p, "the message is no longer in the held queue")
	}
	for _, r := range []string{reason, report.OwnLastError, report.HeadLastError} {
		if r != "" {
			return heldResult(p, own, r), nil
		}
	}
	return heldResult(p, own, fallback), nil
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
