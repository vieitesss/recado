// Package deliver performs recado's one delivery operation: store the
// envelope, push it if the recipient can take it now, otherwise leave it for
// the shim's drain at turn end or session start.
package deliver

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// ErrNonLocalSender means the route requires an identity on this machine.
var ErrNonLocalSender = errors.New("sender must be local")

// Service delivers messages through the store and the known harnesses.
type Service struct {
	Store     *store.Store
	Harnesses harness.Set
	Machines  *machine.Registry
}

// Result is what a delivery did with one envelope. The message carries the
// state it has now and the short id the recipient sees.
type Result struct {
	Message store.Message
	Pushed  bool // handed to the live harness now, rather than left to drain
	Gone    bool // the recipient is registered but has no live session
}

// Deliver stores env and, when the recipient is live and its harness can take
// messages now, hands it over behind any older stored messages, in order.
// Everything from reading the recipient's state to the push happens under the
// recipient's delivery lock, so a turn boundary cannot interleave.
func (s *Service) Deliver(env envelope.Envelope) (Result, error) {
	from, to := env.From, env.To
	if len(env.Attachments) > 0 {
		if to.Upstream {
			// Only the bytes travel; the sender's local path stays local.
			wire := make([]envelope.Attachment, len(env.Attachments))
			for i, a := range env.Attachments {
				wire[i] = envelope.Attachment{Name: a.Name, Data: a.Data}
			}
			env.Attachments = wire
		} else if to.IsLocal() && hasAttachmentPaths(env.Attachments) {
			local, err := localAttachments(env.Attachments)
			if err != nil {
				return Result{}, err
			}
			env.Attachments = local
		}
	}
	if to.Upstream {
		if !from.IsLocal() {
			return Result{}, fmt.Errorf("%w for upstream send: %s", ErrNonLocalSender, from)
		}
		if err := s.Store.AppendOutbox(env); err != nil {
			return Result{}, err
		}
		return Result{Message: store.Message{Envelope: env, Short: strings.ToLower(env.ID), State: store.StateStored}}, nil
	}
	if !to.IsLocal() {
		if !from.IsLocal() {
			return Result{}, fmt.Errorf("%w for remote send: %s", ErrNonLocalSender, from)
		}
		return s.deliverRemote(env, from, to)
	}
	agent, err := s.Store.ResolveRecipient(to.Agent)
	if err != nil {
		return Result{}, err
	}
	if agent.ID != to.Agent {
		env.To = addr.Local(agent.ID)
	}
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return Result{}, err
	}
	defer release()
	return s.deliverLocked(env, agent.ID)
}

func (s *Service) deliverLocked(env envelope.Envelope, id string) (res Result, err error) {
	var releaseFiles func()
	cleanupFiles := false
	if len(env.Attachments) > 0 && !hasAttachmentPaths(env.Attachments) {
		unlockFiles, lockErr := s.lockAttachments()
		if lockErr != nil {
			return Result{}, lockErr
		}
		released := false
		releaseFiles = func() {
			if !released {
				released = true
				unlockFiles()
			}
		}
		defer releaseFiles()
		defer func() {
			if err == nil || !cleanupFiles {
				return
			}
			if cleanupErr := s.cleanupUnstoredAttachments(id, env.ID); cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
			}
		}()
		if validationErr := ValidateIncomingAttachments(env.Attachments); validationErr != nil {
			return Result{}, validationErr
		}
		existing, found, findErr := s.existingMessage(id, env.ID)
		if findErr != nil {
			return Result{}, findErr
		}
		if found {
			env.Attachments = existing.Envelope.Attachments
		} else {
			cleanupFiles = true
			stored, storeErr := s.storeAttachments(id, env.ID, env.Attachments)
			if storeErr != nil {
				return Result{}, storeErr
			}
			env.Attachments = stored
		}
	}
	agent, err := s.Store.Lookup(id)
	if err != nil {
		return Result{}, err
	}
	h, ok := s.Harnesses.Lookup(agent.Harness)
	live := agent.Live()
	got, err := s.Store.Append(id, env, ok && live && (h.QueuesWhileBusy() || agent.State == store.AgentIdle))
	if err != nil {
		if got.Message.Envelope.ID != "" {
			cleanupFiles = false
			return Result{Message: got.Message, Gone: !live}, err
		}
		return Result{}, err
	}
	cleanupFiles = false
	if releaseFiles != nil {
		releaseFiles()
	}
	res = Result{Message: store.Message{Envelope: env, Short: got.Message.Short, State: got.Message.State}, Gone: !live}
	if !got.ClaimRecorded {
		return res, nil
	}
	pushed, rest := s.push(agent, h, got.Claimed)
	released, err := s.release(id, rest)
	if err != nil {
		return res, err
	}
	for _, msg := range pushed {
		if msg.Envelope.ID == env.ID {
			res.Pushed = true
			res.Message.State = store.StateQueued
			return res, nil
		}
	}
	res.Message = got.Message
	if state, ok := released[got.Message.Envelope.ID]; ok {
		res.Message.State = state
	}
	return res, nil
}

func (s *Service) push(agent store.Agent, h harness.Harness, msgs []store.Message) (pushed, rest []store.Message) {
	for i, msg := range msgs {
		text := envelope.Render(msg.Envelope, msg.Short)
		if err := h.Push(agent, harness.Outgoing{Envelope: msg.Envelope, Text: text}); err != nil {
			return pushed, msgs[i:]
		}
		pushed = append(pushed, msg)
		// A settlement that cannot be written leaves the claim in place: a later
		// drain may deliver the message again, never lose it.
		_ = s.Store.SettleClaim(agent.ID, []string{msg.Envelope.ID})
	}
	return pushed, nil
}

// release returns msgs to stored and reports the state each has now.
func (s *Service) release(id string, msgs []store.Message) (map[string]store.MessageState, error) {
	ids := make([]string, len(msgs))
	for i, msg := range msgs {
		ids[i] = msg.Envelope.ID
	}
	return s.Store.Release(id, ids...)
}

// Reply answers the message query in from's mailbox. The answer goes to that
// message's sender, carries its id in reply_to, and copies its meta.
func (s *Service) Reply(from addr.Address, query, body string, attachments ...envelope.Attachment) (Result, error) {
	if !from.IsLocal() {
		return Result{}, fmt.Errorf("%w for reply: %s", ErrNonLocalSender, from)
	}
	msg, err := s.Store.Resolve(from.Agent, query)
	if err != nil {
		return Result{}, err
	}
	orig := msg.Envelope
	env, err := envelope.New(from, orig.From, envelope.KindAnswer, body, orig.Meta)
	if err != nil {
		return Result{}, err
	}
	env.ReplyTo = orig.ID
	if len(attachments) > 0 {
		env.Attachments = append([]envelope.Attachment(nil), attachments...)
	}
	return s.Deliver(env)
}

type drainResult struct {
	Pushed []store.Message
	Stored []store.Message
}

func (s *Service) drain(id string) (drainResult, error) {
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return drainResult{}, err
	}
	defer release()
	return s.drainLocked(id)
}

func (s *Service) drainLocked(id string) (drainResult, error) {
	agent, err := s.Store.Lookup(id)
	if err != nil {
		return drainResult{}, err
	}
	msgs, err := s.Store.Mailbox(id, store.MailboxOptions{ClaimableOnly: true, Claim: true})
	if err != nil || len(msgs) == 0 {
		return drainResult{}, err
	}
	h, ok := s.Harnesses.Lookup(agent.Harness)
	if !ok || !agent.Live() || (!h.QueuesWhileBusy() && (agent.State == store.AgentBusy || agent.State == store.AgentAsking)) {
		return drainResult{Stored: msgs}, nil
	}
	pushed, rest := s.push(agent, h, msgs)
	if _, err := s.release(id, rest); err != nil {
		return drainResult{}, err
	}
	return drainResult{Pushed: pushed}, nil
}

func (s *Service) hold(id, harnessName, thread string) (drainResult, error) {
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return drainResult{}, err
	}
	defer release()
	if err := s.restoreThreadLocked(id, harnessName, thread); err != nil {
		return drainResult{}, err
	}
	agent, err := s.Store.Lookup(id)
	if err != nil {
		return drainResult{}, err
	}
	if agent.State == store.AgentAsking {
		// The held turn runs next, so the prompt that stopped the last one is
		// over before its waiting messages are claimed.
		if err := s.Store.SetState(id, store.AgentBusy); err != nil {
			return drainResult{}, err
		}
	}
	msgs, err := s.Store.Mailbox(id, store.MailboxOptions{ExcludeRead: true, Claim: true})
	if err != nil {
		return drainResult{}, err
	}
	if len(msgs) > 0 {
		return drainResult{Stored: msgs}, nil
	}
	return drainResult{}, s.Store.SetState(id, store.AgentIdle)
}

func (s *Service) turnStart(id, harnessName, thread string, prompt *string) error {
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return err
	}
	defer release()
	if err := s.restoreThreadLocked(id, harnessName, thread); err != nil {
		return err
	}
	if err := s.Store.SetState(id, store.AgentBusy); err != nil {
		return err
	}
	if prompt != nil {
		return s.Store.ReconcileQueued(id, *prompt)
	}
	return s.Store.MarkQueuedRead(id)
}

func (s *Service) turnEnd(id, harnessName, thread string) (drainResult, error) {
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return drainResult{}, err
	}
	defer release()
	if err := s.restoreThreadLocked(id, harnessName, thread); err != nil {
		return drainResult{}, err
	}
	if err := s.Store.SetState(id, store.AgentIdle); err != nil {
		return drainResult{}, err
	}
	return s.drainLocked(id)
}

func (s *Service) markIdle(id, harnessName, thread string) error {
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return err
	}
	defer release()
	if err := s.restoreThreadLocked(id, harnessName, thread); err != nil {
		return err
	}
	return s.Store.SetState(id, store.AgentIdle)
}

func (s *Service) markBusy(id, harnessName, thread string) error {
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return err
	}
	defer release()
	if err := s.restoreThreadLocked(id, harnessName, thread); err != nil {
		return err
	}
	return s.Store.SetState(id, store.AgentBusy)
}

// restoreThreadLocked brings a retired entry of the same harness back when a
// turn hook names a thread: a Codex session that kept its address across /new
// and whose session-start was skipped or cut off. The hook's thread becomes
// the endpoint, so a late session-end of the old thread cannot end it. A live
// entry keeps its endpoint, and harnesses that do not set a thread id leave
// their retired entries alone.
func (s *Service) restoreThreadLocked(id, harnessName, thread string) error {
	if thread == "" {
		return nil
	}
	old, err := s.Store.Lookup(id)
	if isMissingOrDamaged(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !old.Retired || old.Harness != harnessName {
		return nil
	}
	old.Retired = false
	old.Endpoint = thread
	return s.Store.Rewrite(old)
}

// changePromptState moves an agent between busy and asking. Asking only
// applies to an agent in a turn: an idle agent stays idle so a push still
// reaches it. Resuming only applies to an agent that is asking. A hook that
// names its thread only changes that live thread's entry: a late event of an
// old thread after /new, or of a gone session, changes nothing. When the state
// does not change it only reads the entry, without locking or writing.
func (s *Service) changePromptState(id, event, thread string) error {
	agent, err := s.Store.Lookup(id)
	if errors.Is(err, store.ErrUnknownAgent) {
		return nil
	}
	if err != nil {
		return err
	}
	_, moves := promptState(agent, event, thread)
	if !moves {
		return nil
	}
	release, err := s.Store.LockDelivery(id)
	if err != nil {
		return err
	}
	defer release()
	agent, err = s.Store.Lookup(id)
	if errors.Is(err, store.ErrUnknownAgent) {
		return nil
	}
	if err != nil {
		return err
	}
	want, moves := promptState(agent, event, thread)
	if !moves {
		return nil
	}
	return s.Store.SetState(id, want)
}

func promptState(agent store.Agent, event, thread string) (store.AgentState, bool) {
	var want store.AgentState
	switch {
	case event == "asking" && agent.State == store.AgentBusy:
		want = store.AgentAsking
	case event == "resumed" && agent.State == store.AgentAsking:
		want = store.AgentBusy
	default:
		return agent.State, false
	}
	if thread != "" && (agent.Endpoint != thread || !agent.Live()) {
		return agent.State, false
	}
	return want, true
}
