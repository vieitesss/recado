package deliver

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// OutboundRoute names where an outbound envelope goes: into the local
// Mailbox, through a command-prefix machine, or into the Outbox.
type OutboundRoute string

const (
	RouteMailbox OutboundRoute = "mailbox"
	RouteCommand OutboundRoute = "command"
	RouteOutbox  OutboundRoute = "outbox"
	RoutePeer    OutboundRoute = "peer"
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
//
// A caller reads the outcome from both values. When err is nil, the envelope
// was delivered and, on a command-prefix route, its Sender enrolled. When err
// is an *EnrollError, the envelope was delivered and Result holds the message,
// but enrolling its Sender failed; only replies may be delayed. Any other error
// means sending failed; Result holds a message only if it was stored before the
// failure.
func (s *Service) Send(env envelope.Envelope, enroll Enroller) (Result, error) {
	return s.deliverOnRoute(env, true, enroll)
}

// PassOn passes on an envelope that arrived finished from another machine,
// which is what Accept calls. It takes the same route as Send and never
// enrolls.
func (s *Service) PassOn(env envelope.Envelope) (Result, error) {
	return s.deliverOnRoute(env, false, nil)
}

// routeOf is the one place that maps a recipient to its outbound route. A
// recado address names a Peer by the name it was pinned under, and an Upstream
// address by its permanent id. The envelope returned is the one to send: a name
// kept from unpinning becomes its Upstream address.
func (s *Service) routeOf(env envelope.Envelope) (OutboundRoute, machine.Peer, envelope.Envelope, error) {
	if env.To.IsLocal() {
		return RouteMailbox, machine.Peer{}, env, nil
	}
	other := RouteCommand
	if env.To.Upstream {
		other = RouteOutbox
	}
	if s.Machines == nil {
		return other, machine.Peer{}, env, nil
	}
	lookup := s.Machines.LookupPeer
	if env.To.Upstream {
		lookup = s.Machines.LookupPeerByID
	}
	p, err := lookup(env.To.Machine)
	switch {
	case err == nil:
		return RoutePeer, p, env, nil
	case !errors.Is(err, machine.ErrUnknownPeer):
		return "", machine.Peer{}, env, err
	case env.To.Upstream:
		return other, machine.Peer{}, env, nil
	}
	u, err := s.Machines.LookupUpstream(env.To.Machine)
	switch {
	case err == nil:
		env.To = upstreamAddress(u.ID, env.To)
		return RouteOutbox, machine.Peer{}, env, nil
	case errors.Is(err, machine.ErrUnknownPeer):
		return other, machine.Peer{}, env, nil
	}
	return "", machine.Peer{}, env, err
}

// upstreamAddress is to on the machine with the permanent id id, which reached
// this one.
func upstreamAddress(id string, to addr.Address) addr.Address {
	return addr.Address{Machine: id, Agent: to.Agent, Upstream: true}
}

// deliverOnRoute sends an envelope along routeOf's choice and reports the
// result. One method per route does the route's work.
func (s *Service) deliverOnRoute(env envelope.Envelope, sending bool, enroll Enroller) (Result, error) {
	route, peer, env, err := s.routeOf(env)
	if err != nil {
		return Result{}, err
	}
	switch route {
	case RouteOutbox:
		return s.toOutbox(env)
	case RoutePeer:
		res, err := s.toPeer(env, peer)
		if errors.Is(err, errUnpinned) {
			return s.deliverOnRoute(env, sending, enroll)
		}
		return res, err
	case RouteCommand:
		return s.toCommand(env, sending, enroll)
	case RouteMailbox:
		return s.toMailbox(env)
	}
	return Result{}, fmt.Errorf("unknown outbound route %q", route)
}

func (s *Service) toOutbox(env envelope.Envelope) (Result, error) {
	if len(env.Attachments) > 0 {
		// Only the bytes travel; the sender's local path stays local.
		wire := make([]envelope.Attachment, len(env.Attachments))
		for i, a := range env.Attachments {
			wire[i] = envelope.Attachment{Name: a.Name, Data: a.Data}
		}
		env.Attachments = wire
	}
	if !env.From.IsLocal() {
		return Result{}, fmt.Errorf("%w for upstream send: %s", ErrNonLocalSender, env.From)
	}
	if err := s.Store.AppendOutbox(env); err != nil {
		return Result{}, err
	}
	return Result{Message: store.Message{Envelope: env, Short: strings.ToLower(env.ID), State: store.StateStored}}, nil
}

func (s *Service) toCommand(env envelope.Envelope, sending bool, enroll Enroller) (Result, error) {
	if !env.From.IsLocal() {
		return Result{}, fmt.Errorf("%w for remote send: %s", ErrNonLocalSender, env.From)
	}
	res, err := s.deliverRemote(env, env.From, env.To)
	if err != nil {
		return res, err
	}
	if sending && env.Kind != envelope.KindUndeliverable {
		if enroll == nil {
			return res, &EnrollError{Machine: env.To.Machine, Err: errors.New("sender enrollment is not configured")}
		}
		if err := enroll(env.To.Machine, env.From.Agent); err != nil {
			return res, &EnrollError{Machine: env.To.Machine, Err: err}
		}
	}
	return res, nil
}

func (s *Service) toMailbox(env envelope.Envelope) (Result, error) {
	if hasAttachmentPaths(env.Attachments) {
		local, err := localAttachments(env.Attachments)
		if err != nil {
			return Result{}, err
		}
		env.Attachments = local
	}
	agent, err := s.Store.ResolveRecipient(env.To.Agent)
	if err != nil {
		return Result{}, err
	}
	if agent.ID != env.To.Agent {
		env.To = addr.Local(agent.ID)
	}
	return s.deliverTo(env, agent.ID)
}
