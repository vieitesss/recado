package deliver

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// OutboundRoute names how an envelope leaves this machine: into the local
// Mailbox, through a command-prefix machine, or into the Outbox.
type OutboundRoute string

const (
	RouteMailbox OutboundRoute = "mailbox"
	RouteCommand OutboundRoute = "command"
	RouteOutbox  OutboundRoute = "outbox"
)

// Enroller records id as a Sender for machine, so replies can come back.
type Enroller func(machine, id string) error

// EnrollError says a message was delivered, but enrolling its Sender or
// starting the Relay that brings replies back failed.
type EnrollError struct {
	Machine string
	Err     error
}

func (e *EnrollError) Error() string {
	return fmt.Sprintf("message delivered, but replies from %s may not arrive by themselves: %v", e.Machine, e.Err)
}

func (e *EnrollError) Unwrap() error { return e.Err }

// Send is the sending entry point for an envelope an agent on this machine
// starts. It routes and sends the envelope, and on a command-prefix route it
// enrolls its Sender, unless the envelope is an Undeliverable notice. The
// Enroller is an argument so a caller cannot forget to supply one; nil reports
// an EnrollError after delivery.
func (s *Service) Send(env envelope.Envelope, enroll Enroller) (Result, error) {
	return s.deliverOnRoute(env, true, enroll)
}

// PassOn is the passing-on entry point for an envelope that arrived finished
// from another machine. It takes the same route as Send and never enrolls.
func (s *Service) PassOn(env envelope.Envelope) (Result, error) {
	return s.deliverOnRoute(env, false, nil)
}

// routeOf is the one place that maps a recipient to its outbound route.
func routeOf(env envelope.Envelope) OutboundRoute {
	switch {
	case env.To.Upstream:
		return RouteOutbox
	case env.To.IsLocal():
		return RouteMailbox
	default:
		return RouteCommand
	}
}

// deliverOnRoute sends an envelope along routeOf's choice and reports the
// route and result. Only the sending entry point enrolls, and only for the
// command-prefix route and a message that is not an Undeliverable notice.
func (s *Service) deliverOnRoute(env envelope.Envelope, sending bool, enroll Enroller) (res Result, err error) {
	route := routeOf(env)
	res.Route = route
	switch route {
	case RouteOutbox:
		if len(env.Attachments) > 0 {
			// Only the bytes travel; the sender's local path stays local.
			wire := make([]envelope.Attachment, len(env.Attachments))
			for i, a := range env.Attachments {
				wire[i] = envelope.Attachment{Name: a.Name, Data: a.Data}
			}
			env.Attachments = wire
		}
		if !env.From.IsLocal() {
			return res, fmt.Errorf("%w for upstream send: %s", ErrNonLocalSender, env.From)
		}
		if err := s.Store.AppendOutbox(env); err != nil {
			return res, err
		}
		res.Message = store.Message{Envelope: env, Short: strings.ToLower(env.ID), State: store.StateStored}
	case RouteCommand:
		if !env.From.IsLocal() {
			return res, fmt.Errorf("%w for remote send: %s", ErrNonLocalSender, env.From)
		}
		res, err = s.deliverRemote(env, env.From, env.To)
		res.Route = route
		if err != nil {
			return res, err
		}
	case RouteMailbox:
		if len(env.Attachments) > 0 && hasAttachmentPaths(env.Attachments) {
			local, err := localAttachments(env.Attachments)
			if err != nil {
				return res, err
			}
			env.Attachments = local
		}
		agent, err := s.Store.ResolveRecipient(env.To.Agent)
		if err != nil {
			return res, err
		}
		if agent.ID != env.To.Agent {
			env.To = addr.Local(agent.ID)
		}
		res, err = s.deliverTo(env, agent.ID)
		res.Route = route
		if err != nil {
			return res, err
		}
	default:
		return res, fmt.Errorf("unknown outbound route %q", route)
	}
	if sending && route == RouteCommand && env.Kind != envelope.KindUndeliverable {
		if enroll == nil {
			return res, &EnrollError{Machine: env.To.Machine, Err: errors.New("sender enrollment is not configured")}
		}
		if err := enroll(env.To.Machine, env.From.Agent); err != nil {
			return res, &EnrollError{Machine: env.To.Machine, Err: err}
		}
		res.Enrolled = true
	}
	return res, nil
}
