package deliver

import (
	"errors"
	"fmt"
	"slices"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// UnknownMachine is the machine a command prefix does not name: an envelope
// arriving that way keeps its sender as given and its recipient as addressed.
const UnknownMachine = ""

// Outcome is what accepting an envelope from another machine came to.
type Outcome int

const (
	Accepted Outcome = iota
	AlreadyHad
	Refused
	TryLater
)

// Refusal says why an envelope was refused.
type Refusal int

const (
	RefusedRecipient Refusal = iota
	RefusedAttachment
	RefusedRoute
)

// Route says what an incoming route knows and allows.
type Route struct {
	// AcceptedUpstream names the Upstream machines a recipient may name. It is
	// nil when the route takes the recipient as addressed.
	AcceptedUpstream []string
	// NoteBadAttachments drops bad Attachments and notes them in the Body
	// instead of refusing the envelope.
	NoteBadAttachments bool
	// AlreadyDealt returns the file that shows the message id was already
	// dealt with, or "" when it was not. It runs before the recipient is
	// resolved.
	AlreadyDealt func(id string) (string, error)
	// Stored reports whether an envelope whose delivery failed is in the
	// recipient's Mailbox anyway. nil uses the delivery Result's message id.
	Stored func(agentID, msgID string) bool
}

// Answer is what accepting an incoming envelope came to.
type Answer struct {
	Outcome Outcome
	Result  Result
	// Envelope is the incoming envelope after the route dropped bad
	// Attachments and noted them in its Body, before route rewrites.
	Envelope envelope.Envelope
	// Agent is the local agent id the envelope was resolved to, when resolved.
	Agent string
	// Refusal says why when Outcome is Refused.
	Refusal Refusal
	// Reason is safe to send back when Outcome is Refused.
	Reason string
	// Err is the raw cause when Outcome is Refused or TryLater.
	Err error
	// File is the file that holds an AlreadyHad message, when known.
	File string
	// Stored says a TryLater envelope is in the recipient's Mailbox anyway.
	Stored bool
}

// Accept takes an envelope from another machine, fromMachine naming the
// machine it is known to come from or UnknownMachine, and answers what came of
// it.
func (s *Service) Accept(env envelope.Envelope, fromMachine string, route Route) Answer {
	if len(env.Attachments) > 0 {
		if err := ValidateIncomingAttachments(env.Attachments); err != nil {
			if !route.NoteBadAttachments {
				return Answer{Outcome: Refused, Refusal: RefusedAttachment, Envelope: env, Reason: err.Error(), Err: err}
			}
			env.Attachments = nil
			env.Body = envelope.AttachmentsRejected(env.Body, err.Error())
		}
	}
	incoming := env
	if route.AlreadyDealt != nil {
		file, err := route.AlreadyDealt(env.ID)
		if err != nil {
			return Answer{Outcome: TryLater, Envelope: incoming, Err: err}
		}
		if file != "" {
			return Answer{Outcome: AlreadyHad, Envelope: incoming, File: file}
		}
	}
	if fromMachine != UnknownMachine && !env.From.IsLocal() {
		err := fmt.Errorf("invalid remote sender %q", env.From)
		return Answer{Outcome: Refused, Refusal: RefusedRoute, Envelope: incoming, Reason: err.Error(), Err: err}
	}
	if route.AcceptedUpstream != nil {
		if !env.To.Upstream || !slices.Contains(route.AcceptedUpstream, env.To.Machine) {
			err := fmt.Errorf("invalid upstream recipient %q", env.To)
			return Answer{Outcome: Refused, Refusal: RefusedRoute, Envelope: incoming, Reason: err.Error(), Err: err}
		}
		if fromMachine != UnknownMachine {
			env.From = addr.Address{Machine: fromMachine, Agent: env.From.Agent}
		}
		ans := s.acceptUpstream(env, route)
		ans.Envelope = incoming
		return ans
	}
	res, err := s.Deliver(env)
	if err != nil {
		agent := res.Message.Envelope.To.Agent
		if isUnresolvedRecipient(err) {
			return Answer{Outcome: Refused, Refusal: RefusedRecipient, Envelope: incoming, Agent: agent, Reason: NoticeReason(env, err), Err: err}
		}
		stored := res.Message.Envelope.ID != ""
		return Answer{Outcome: TryLater, Result: res, Envelope: incoming, Agent: agent, Err: err, Stored: stored}
	}
	agent := res.Message.Envelope.To.Agent
	if res.Repeated {
		return Answer{Outcome: AlreadyHad, Result: res, Envelope: incoming, Agent: agent, File: s.Store.MailboxPath(agent)}
	}
	return Answer{Outcome: Accepted, Result: res, Envelope: incoming, Agent: agent}
}

func (s *Service) acceptUpstream(env envelope.Envelope, route Route) Answer {
	agent, err := s.Store.ResolveRecipient(env.To.Agent)
	if err != nil {
		if isUnresolvedRecipient(err) {
			return Answer{Outcome: Refused, Refusal: RefusedRecipient, Reason: NoticeReason(env, err), Err: err}
		}
		return Answer{Outcome: TryLater, Err: err}
	}
	env.To = addr.Local(agent.ID)
	res, err := s.deliverTo(env, agent.ID)
	if err != nil {
		if isUnresolvedRecipient(err) {
			return Answer{Outcome: Refused, Refusal: RefusedRecipient, Agent: agent.ID, Reason: NoticeReason(env, err), Err: err}
		}
		stored := res.Message.Envelope.ID != ""
		if route.Stored != nil {
			stored = route.Stored(agent.ID, env.ID)
		}
		return Answer{Outcome: TryLater, Result: res, Agent: agent.ID, Err: err, Stored: stored}
	}
	if res.Repeated {
		return Answer{Outcome: AlreadyHad, Result: res, Agent: agent.ID, File: s.Store.MailboxPath(agent.ID)}
	}
	return Answer{Outcome: Accepted, Result: res, Agent: agent.ID}
}

func isUnresolvedRecipient(err error) bool {
	if errors.Is(err, store.ErrUnknownAgent) || errors.Is(err, store.ErrAmbiguousName) {
		return true
	}
	var damaged *store.DamagedError
	return errors.As(err, &damaged)
}
