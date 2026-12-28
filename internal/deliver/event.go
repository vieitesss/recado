package deliver

import (
	"strings"

	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// handover is the messages one session event claimed for its harness. The
// caller writes the response, then settles them; a failed write releases them
// to stored, so a crash between the two leaves them claimed and never lost.
type handover struct {
	id      string
	drained drainResult
	read    bool
}

func (h handover) settle(s *Service) error {
	if len(h.drained.Stored) == 0 {
		return nil
	}
	ids := make([]string, len(h.drained.Stored))
	for i, msg := range h.drained.Stored {
		ids[i] = msg.Envelope.ID
	}
	if h.read {
		return s.Store.MarkRead(h.id, ids)
	}
	return s.Store.MarkHandedOver(h.id, ids)
}

func (h handover) release(s *Service) {
	if len(h.drained.Stored) == 0 {
		return
	}
	_, _ = s.release(h.id, h.drained.Stored)
}

// configureAgent runs the harness's hook configuration, which may run rex,
// outside the delivery lock, then applies the policy shared by every event.
func configureAgent(agent *store.Agent, configure func(*store.Agent) error, busy bool) error {
	if configure != nil {
		if err := configure(agent); err != nil {
			return err
		}
	}
	agent.Model = strings.TrimSpace(agent.Model)
	if busy {
		agent.State = store.AgentBusy
	}
	return nil
}

// started handles a session start: refuses a foreign owner, configures the
// agent outside the lock, registers it, retires superseded ids, archives gone
// entries and drains its mailbox. goesOn leaves the recorded state and mailbox
// as they are; keepStored returns messages the session cannot take to stored;
// replaceQueued returns messages queued by a replaced same-process session to
// stored before this session drains.
func (s *Service) started(agent store.Agent, goesOn, keepStored, replaceQueued bool, configure func(*store.Agent) error) (handover, error) {
	if err := s.refuseForeignAgent(agent); err != nil {
		return handover{}, err
	}
	if err := configureAgent(&agent, configure, false); err != nil {
		return handover{}, err
	}
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return handover{}, err
	}
	err = s.registerLocked(agent, goesOn, replaceQueued)
	release()
	if err != nil {
		return handover{}, err
	}
	if err := s.retirePrior(agent); err != nil {
		return handover{}, err
	}
	// Keeps gone agents out of later listings. What fails or is in use now is
	// left for a later start.
	_ = s.Store.ArchiveGone(agent.ID)
	h := handover{id: agent.ID}
	if goesOn {
		return h, nil
	}
	release, err = s.Store.LockDelivery(agent.ID)
	if err != nil {
		return handover{}, err
	}
	drained, err := s.drainLocked(agent.ID)
	if keepStored && err == nil && len(drained.Stored) > 0 {
		_, _ = s.release(agent.ID, drained.Stored)
		drained.Stored = nil
	}
	release()
	if err != nil {
		return handover{}, err
	}
	h.drained = drained
	return h, nil
}

type turnPrepare struct {
	missing bool
	repair  bool
}

// prepareTurn does the unlocked checks a turn event needs. It reports handled
// when the hook comes from a session another live process has replaced. Slow
// configuration runs here, before the delivery lock is taken.
func (s *Service) prepareTurn(agent *store.Agent, process int, busy bool, configure func(*store.Agent) error) (turnPrepare, bool, error) {
	if err := s.refuseForeignAgent(*agent); err != nil {
		return turnPrepare{}, false, err
	}
	if process > 0 {
		old, err := s.Store.Lookup(agent.ID)
		switch {
		case isMissingOrDamaged(err):
			if err := configureAgent(agent, configure, busy); err != nil {
				return turnPrepare{}, false, err
			}
			return turnPrepare{missing: true}, false, nil
		case err != nil:
			return turnPrepare{}, false, err
		case old.PID > 0 && old.ReplacedBy(process):
			if old.Live() {
				return turnPrepare{}, true, nil
			}
			if old.KnownGone() {
				if err := configureAgent(agent, configure, busy); err != nil {
					return turnPrepare{}, false, err
				}
				return turnPrepare{repair: true}, false, nil
			}
		}
		return turnPrepare{}, false, nil
	}
	_, err := s.Store.Lookup(agent.ID)
	if isMissingOrDamaged(err) {
		if err := configureAgent(agent, configure, busy); err != nil {
			return turnPrepare{}, false, err
		}
		return turnPrepare{missing: true}, false, nil
	}
	if err != nil {
		return turnPrepare{}, false, err
	}
	return turnPrepare{}, false, nil
}

// turn brings the agent's entry up to date for a turn event and runs fn with
// its delivery lock held. A turn of a missing entry configures and registers
// it under one lock; a replaced dead process is registered, then its process's
// other sessions retired before fn runs.
func (s *Service) turn(agent store.Agent, process int, busy bool, configure func(*store.Agent) error, fn func() error) error {
	prep, handled, err := s.prepareTurn(&agent, process, busy, configure)
	if err != nil || handled {
		return err
	}
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return err
	}
	if prep.repair {
		old, lookupErr := s.Store.Lookup(agent.ID)
		if lookupErr == nil && !old.KnownGone() {
			if old.Live() && old.ReplacedBy(process) {
				release()
				return nil
			}
			err = fn()
			release()
			return err
		}
		if err := s.registerLocked(agent, false, false); err != nil {
			release()
			return err
		}
		release()
		if err := s.retirePrior(agent); err != nil {
			return err
		}
		release, err = s.Store.LockDelivery(agent.ID)
		if err != nil {
			return err
		}
		err = fn()
		release()
		return err
	}
	if prep.missing {
		_, lookupErr := s.Store.Lookup(agent.ID)
		if isMissingOrDamaged(lookupErr) {
			if err := s.registerReplacing(agent, lookupErr); err != nil {
				release()
				return err
			}
		} else if lookupErr != nil {
			release()
			return lookupErr
		} else if err := s.refuseForeignAgent(agent); err != nil {
			release()
			return err
		}
	}
	err = fn()
	release()
	return err
}

// turnBegan handles a turn start: restores a retired thread, marks the agent
// busy and reconciles the messages the turn carried.
func (s *Service) turnBegan(agent store.Agent, process int, thread string, prompt *string, deferRead bool, configure func(*store.Agent) error) (handover, error) {
	err := s.turn(agent, process, true, configure, func() error {
		if err := s.restoreThreadLocked(agent.ID, agent.Harness, thread); err != nil {
			return err
		}
		if err := s.Store.SetState(agent.ID, store.AgentBusy); err != nil {
			return err
		}
		if prompt != nil {
			return s.Store.ReconcileQueued(agent.ID, *prompt)
		}
		if deferRead {
			return nil
		}
		return s.Store.MarkQueuedRead(agent.ID)
	})
	if err != nil {
		return handover{}, err
	}
	return handover{id: agent.ID}, nil
}

// turnEnded handles a turn end: restores a retired thread, records the state
// the turn's dialect asks for, and claims messages to hand over when it holds
// or drains them otherwise.
func (s *Service) turnEnded(agent store.Agent, process int, thread string, turnEnd harness.TurnEnd, configure func(*store.Agent) error) (handover, error) {
	h := handover{id: agent.ID}
	err := s.turn(agent, process, false, configure, func() error {
		if err := s.restoreThreadLocked(agent.ID, agent.Harness, thread); err != nil {
			return err
		}
		switch turnEnd {
		case harness.TurnEndBusy:
			return s.Store.SetState(agent.ID, store.AgentBusy)
		case harness.TurnEndIdle:
			return s.Store.SetState(agent.ID, store.AgentIdle)
		case harness.TurnEndHold:
			drained, err := s.holdLocked(agent.ID)
			if err != nil {
				return err
			}
			h.drained = drained
			h.read = true
			return nil
		default:
			if err := s.Store.SetState(agent.ID, store.AgentIdle); err != nil {
				return err
			}
			drained, err := s.drainLocked(agent.ID)
			if err != nil {
				return err
			}
			h.drained = drained
			return nil
		}
	})
	if err != nil {
		return handover{}, err
	}
	return h, nil
}

func (s *Service) holdLocked(id string) (drainResult, error) {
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
