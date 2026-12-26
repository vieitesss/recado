package deliver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// UnknownHookEvent is a lifecycle event the delivery service does not handle.
type UnknownHookEvent string

func (e UnknownHookEvent) Error() string {
	return fmt.Sprintf("unknown hook event %q: want session-start, turn-start, turn-end, asking or resumed", string(e))
}

// ForeignAgent is a hook for one harness naming an agent whose live session
// another harness owns. Handling it would take that session's registry entry
// and mailbox over, which is what a harness spawning another one produces when
// the child inherits the parent's address.
type ForeignAgent struct {
	ID      string // the agent the hook names
	Harness string // the harness the hook runs for
	Owner   string // the harness whose live session owns the id
}

func (e ForeignAgent) Error() string {
	return fmt.Sprintf("agent %s is live in harness %s: a %s hook cannot handle it", e.ID, e.Owner, e.Harness)
}

// Hook handles a lifecycle plan and writes its response. Agent supplies the
// session-start registration and the fallback if a turn hook fires first. The
// standard writer must be non-nil; it is used when the adapter's Response does
// not speak for this hook. The delivery lock is not held while writing. On
// output failure, release of unhanded claims is best-effort, as for KeepStored.
func (s *Service) Hook(agent store.Agent, plan harness.HookPlan, out io.Writer, json bool, standard func(io.Writer, []store.Message, []store.Message, bool) error) error {
	if plan.Ignore {
		return nil
	}
	if plan.Event == "asking" || plan.Event == "resumed" {
		if err := s.changePromptState(agent.ID, plan.Event, plan.ThreadID); err != nil {
			return err
		}
		return writeHookResponse(plan, out, drainResult{}, json, standard)
	}
	if plan.Event == "session-end" {
		return s.endSession(agent, plan)
	}
	configure := plan.Configure
	plan.Configure = func(agent *store.Agent) error {
		if configure != nil {
			if err := configure(agent); err != nil {
				return err
			}
		}
		agent.Model = strings.TrimSpace(agent.Model)
		if plan.Event == "turn-start" {
			// The turn is already running when its registration is written.
			agent.State = store.AgentBusy
		}
		return nil
	}
	id := agent.ID
	if err := s.refuseForeignAgent(agent); err != nil {
		return err
	}
	if plan.Event == "turn-start" || plan.Event == "turn-end" {
		handled, err := s.replaceTurnProcess(agent, plan, out, json, standard)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
	}
	var drained drainResult
	var err error
	switch plan.Event {
	case "session-start":
		if plan.Configure != nil {
			if err := plan.Configure(&agent); err != nil {
				return err
			}
		}
		if err := s.register(agent, plan.KeepSession); err != nil {
			return err
		}
		if err := s.retirePrior(agent); err != nil {
			return err
		}
		// Keeps gone agents out of later listings. What fails or is in use now is
		// left for a later start.
		_ = s.Store.ArchiveGone(agent.ID)
		if plan.KeepSession {
			break
		}
		drained, err = s.drain(id)
		if err == nil && plan.KeepStored && len(drained.Stored) > 0 {
			_, _ = s.release(id, drained.Stored)
			drained.Stored = nil
		}
	case "turn-start":
		if err := s.ensureHookAgent(agent, plan.Configure); err != nil {
			return err
		}
		if err := s.turnStart(id, agent.Harness, plan.ThreadID, plan.TurnPrompt); err != nil {
			return err
		}
	case "turn-end":
		if err := s.ensureHookAgent(agent, plan.Configure); err != nil {
			return err
		}
		switch plan.TurnEnd {
		case harness.TurnEndBusy:
			err = s.markBusy(id, agent.Harness, plan.ThreadID)
		case harness.TurnEndIdle:
			err = s.markIdle(id, agent.Harness, plan.ThreadID)
		case harness.TurnEndHold:
			drained, err = s.hold(id, agent.Harness, plan.ThreadID)
		default:
			drained, err = s.turnEnd(id, agent.Harness, plan.ThreadID)
		}
	default:
		return UnknownHookEvent(plan.Event)
	}
	if err != nil {
		return err
	}
	if err := writeHookResponse(plan, out, drained, json, standard); err != nil {
		_, _ = s.release(id, drained.Stored)
		return err
	}
	if len(drained.Stored) > 0 {
		ids := make([]string, len(drained.Stored))
		for i, msg := range drained.Stored {
			ids[i] = msg.Envelope.ID
		}
		if plan.TurnEnd == harness.TurnEndHold {
			if err := s.Store.MarkRead(id, ids); err != nil {
				return err
			}
		} else if err := s.Store.MarkHandedOver(id, ids); err != nil {
			return err
		}
	}
	return nil
}

// endSession marks a Codex thread gone and returns everything it queued to
// stored. An event naming another process, harness, thread or no entry is a
// no-op so a late end from an old runtime cannot end a resumed session.
func (s *Service) endSession(agent store.Agent, plan harness.HookPlan) error {
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return err
	}
	defer release()
	old, err := s.Store.Lookup(agent.ID)
	if isMissingOrDamaged(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if old.Harness != agent.Harness {
		return nil
	}
	if plan.ThreadID == "" || old.Endpoint != plan.ThreadID {
		return nil
	}
	if plan.Process <= 0 || old.ReplacedBy(plan.Process) {
		return nil
	}
	// An entry of another PID namespace cannot be judged as this process's.
	if !old.Live() && !old.KnownGone() {
		return nil
	}
	// Return queued messages before retiring the entry. If the write fails or
	// the hook is killed in between, the entry stays live, as before, rather
	// than a retired thread reviving with its messages marked read.
	if err := s.Store.ReleaseQueued(agent.ID); err != nil {
		return err
	}
	if !old.Retired {
		old.Retired = true
		if err := s.Store.Rewrite(old); err != nil {
			return err
		}
	}
	return nil
}

type hookDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// writeHookResponse writes the stdout the plan's dialect asks for. A Stop
// hand-over renders the queued messages once and builds the harness's
// decision; a harness whose NonStop line is set prints it for hooks that are
// not a Stop hand-over; everything else uses the standard shim report.
//
// A dialect with a NonStop line sets its decision word on every hook, so only a
// held turn is a hand-over for it. One without sets it where --hold asked for a
// decision, which includes a failed Claude Code turn: that one has nothing to
// hand over and prints nothing.
func writeHookResponse(plan harness.HookPlan, out io.Writer, drained drainResult, json bool, standard func(io.Writer, []store.Message, []store.Message, bool) error) error {
	if plan.Silent {
		return nil
	}
	if len(drained.Stored) > 0 && isNullDevice(out) {
		return errors.New("hook stdout is the null device: messages cannot be handed over")
	}
	if plan.Response.StopDecision != "" && (plan.TurnEnd == harness.TurnEndHold || plan.Response.NonStop == "") {
		return writeStopDecision(out, plan.Response, drained.Stored)
	}
	if plan.Response.NonStop != "" {
		return writeResponseLine(out, plan.Response.NonStop)
	}
	return standard(out, drained.Pushed, drained.Stored, json)
}

func writeResponseLine(w io.Writer, response string) error {
	_, err := fmt.Fprintln(w, response)
	return err
}

// isNullDevice reports whether w is /dev/null, where Go puts a process's
// stdout when it starts with fd 1 closed: writes appear to succeed but no
// harness ever sees the hook response.
func isNullDevice(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)
	if err != nil {
		return false
	}
	return os.SameFile(info, null)
}

func writeStopDecision(w io.Writer, response harness.HookResponse, stored []store.Message) error {
	if len(stored) == 0 {
		if response.EmptyStop == "" {
			return nil
		}
		return writeResponseLine(w, response.EmptyStop)
	}
	texts := make([]string, len(stored))
	for i, msg := range stored {
		texts[i] = envelope.Render(msg.Envelope, msg.Short)
	}
	out, err := json.Marshal(hookDecision{Decision: response.StopDecision, Reason: strings.Join(texts, "\n\n")})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(out))
	return err
}

// replaceTurnProcess compares the process a turn hook comes from with the one
// its entry names. Another live process means this hook comes from a replaced
// session: nothing changes and the harness gets the empty hand-over answer. A
// dead registered process means the turn comes from a new session, so it is
// registered like a session start first, returning queued messages to stored.
// It reports whether it answered the hook itself.
func (s *Service) replaceTurnProcess(agent store.Agent, plan harness.HookPlan, out io.Writer, json bool, standard func(io.Writer, []store.Message, []store.Message, bool) error) (bool, error) {
	if plan.Process <= 0 {
		return false, nil
	}
	old, err := s.Store.Lookup(agent.ID)
	if isMissingOrDamaged(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if old.PID <= 0 || !old.ReplacedBy(plan.Process) {
		return false, nil
	}
	if old.Live() {
		return true, writeHookResponse(plan, out, drainResult{}, json, standard)
	}
	if !old.KnownGone() {
		return false, nil
	}
	if plan.Configure != nil {
		if err := plan.Configure(&agent); err != nil {
			return false, err
		}
	}
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return false, err
	}
	old, err = s.Store.Lookup(agent.ID)
	if err == nil && !old.KnownGone() {
		release()
		if old.Live() && old.ReplacedBy(plan.Process) {
			return true, writeHookResponse(plan, out, drainResult{}, json, standard)
		}
		return false, nil
	}
	if err := s.registerLocked(agent, false); err != nil {
		release()
		return false, err
	}
	release()
	if err := s.retirePrior(agent); err != nil {
		return false, err
	}
	return false, nil
}

func isDamaged(err error) bool {
	var damaged *store.DamagedError
	return errors.As(err, &damaged)
}

func isMissingOrDamaged(err error) bool {
	return errors.Is(err, store.ErrUnknownAgent) || isDamaged(err)
}

// registerReplacing registers agent over an unknown or damaged entry. A
// damaged entry has whatever was queued for its process returned to stored
// before the new entry takes its place; a failed release keeps the old entry.
func (s *Service) registerReplacing(agent store.Agent, lookupErr error) error {
	if isDamaged(lookupErr) {
		if err := s.Store.ReleaseQueued(agent.ID); err != nil {
			return err
		}
	}
	return s.Store.Register(agent)
}

func (s *Service) refuseForeignAgent(agent store.Agent) error {
	if agent.Harness == "" {
		return nil
	}
	owner, err := s.Store.Lookup(agent.ID)
	if isMissingOrDamaged(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner.Harness == "" || owner.Harness == agent.Harness || !owner.Live() {
		return nil
	}
	return ForeignAgent{ID: agent.ID, Harness: agent.Harness, Owner: owner.Harness}
}

func (s *Service) retirePrior(agent store.Agent) error {
	h, ok := s.Harnesses.Lookup(agent.Harness)
	if !ok {
		return nil
	}
	if single, ok := h.(harness.SingleSession); !ok || !single.SingleSession() {
		return nil
	}
	return s.Store.RetireOthers(agent.PID, agent.Harness, agent.ID)
}

// register records the session that just started. Messages still queued for an
// earlier process return to stored first, so that a crash in between is
// repaired by the next start. A session that goes on keeps the state it had
// recorded. Without a reported model, a start in the same process keeps the
// recorded model and another process leaves it empty. The creator stays with
// the agent until a start reports one.
func (s *Service) register(agent store.Agent, goesOn bool) error {
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return err
	}
	defer release()
	return s.registerLocked(agent, goesOn)
}

func (s *Service) registerLocked(agent store.Agent, goesOn bool) error {
	old, err := s.Store.Lookup(agent.ID)
	switch {
	case err == nil:
		if goesOn {
			agent.State, agent.StateTS = old.State, old.StateTS
		}
		restarted := old.ReplacedBy(agent.PID)
		if agent.Model == "" && !restarted {
			agent.Model = old.Model
		}
		if agent.LaunchedBy == "" {
			agent.LaunchedBy = old.LaunchedBy
		}
		if restarted {
			if err := s.Store.ReleaseQueued(agent.ID); err != nil {
				return err
			}
		}
	case isMissingOrDamaged(err):
		return s.registerReplacing(agent, err)
	default:
		return err
	}
	return s.Store.Register(agent)
}

// ensureHookAgent registers the agent a turn hook names when no session start
// did. Configure is slow (it runs rex), so it runs before the delivery lock is
// taken; a record made in the meantime is kept, and checked as Hook checked the
// one it found.
func (s *Service) ensureHookAgent(agent store.Agent, configure func(*store.Agent) error) error {
	_, err := s.Store.Lookup(agent.ID)
	if err == nil {
		return nil
	}
	if !isMissingOrDamaged(err) {
		return err
	}
	if configure != nil {
		if err := configure(&agent); err != nil {
			return err
		}
	}
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return err
	}
	defer release()
	_, err = s.Store.Lookup(agent.ID)
	if isMissingOrDamaged(err) {
		return s.registerReplacing(agent, err)
	}
	if err != nil {
		return err
	}
	return s.refuseForeignAgent(agent)
}
