package deliver

import (
	"context"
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
	// AcceptedUpstream names the Upstream machines a recipient may name. nil
	// takes the recipient as addressed and skips the recipient check. A non-nil
	// slice checks the recipient, and an empty one accepts no machine and
	// refuses every recipient.
	AcceptedUpstream []string
	// NoteBadAttachments drops bad Attachments and notes them in the Body
	// instead of refusing the envelope.
	NoteBadAttachments bool
	// AlreadyDealt returns the file that shows the message id was already
	// dealt with, or "" when it was not. It runs before the recipient is
	// resolved.
	AlreadyDealt func(id string) (string, error)
	// Context cancels waits for a Mailbox lock while accepting. nil never
	// cancels.
	Context context.Context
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
	// Stored says a refused or TryLater envelope is in the recipient's Mailbox
	// anyway.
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
	if fromMachine != UnknownMachine {
		if !env.From.IsLocal() {
			err := fmt.Errorf("invalid remote sender %q", env.From)
			return Answer{Outcome: Refused, Refusal: RefusedRoute, Envelope: incoming, Reason: err.Error(), Err: err}
		}
		env.From = addr.Address{Machine: fromMachine, Agent: env.From.Agent}
	}
	agent := ""
	if route.AcceptedUpstream != nil {
		if !env.To.Upstream || !slices.Contains(route.AcceptedUpstream, env.To.Machine) {
			err := fmt.Errorf("invalid upstream recipient %q", env.To)
			return Answer{Outcome: Refused, Refusal: RefusedRoute, Envelope: incoming, Reason: err.Error(), Err: err}
		}
		resolved, err := s.Store.ResolveRecipient(env.To.Agent)
		if err != nil {
			if isUnresolvedRecipient(err) {
				return Answer{Outcome: Refused, Refusal: RefusedRecipient, Envelope: incoming, Reason: NoticeReason(env, err), Err: err}
			}
			return Answer{Outcome: TryLater, Envelope: incoming, Err: err}
		}
		agent = resolved.ID
		env.To = addr.Local(agent)
	}
	ctx := route.Context
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := s.Deliver(env)
	if err != nil {
		if agent == "" {
			agent = res.Message.Envelope.To.Agent
		}
		stored, lookupErr := s.storedMessage(ctx, agent, env.ID)
		if isUnresolvedRecipient(err) {
			if lookupErr != nil && ctx.Err() != nil {
				return Answer{Outcome: TryLater, Envelope: incoming, Agent: agent, Err: lookupErr}
			}
			return Answer{Outcome: Refused, Refusal: RefusedRecipient, Envelope: incoming, Agent: agent, Reason: NoticeReason(env, err), Err: err, Stored: stored}
		}
		return Answer{Outcome: TryLater, Result: res, Envelope: incoming, Agent: agent, Err: err, Stored: stored}
	}
	if agent == "" {
		agent = res.Message.Envelope.To.Agent
	}
	if res.Repeated {
		return Answer{Outcome: AlreadyHad, Result: res, Envelope: incoming, Agent: agent, File: s.Store.MailboxPath(agent)}
	}
	return Answer{Outcome: Accepted, Result: res, Envelope: incoming, Agent: agent}
}

func (s *Service) storedMessage(ctx context.Context, agent, msgID string) (bool, error) {
	if agent == "" {
		return false, nil
	}
	return s.Store.MailboxContainsContext(ctx, agent, msgID)
}

func isUnresolvedRecipient(err error) bool {
	if errors.Is(err, store.ErrUnknownAgent) || errors.Is(err, store.ErrAmbiguousName) {
		return true
	}
	var damaged *store.DamagedError
	return errors.As(err, &damaged)
}
