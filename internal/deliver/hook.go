package deliver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

// UnknownHookEvent is a lifecycle event the delivery service does not handle.
type UnknownHookEvent string

func (e UnknownHookEvent) Error() string {
	return fmt.Sprintf("unknown hook event %q: want session-start, turn-start, turn-end, message-read, asking or resumed", string(e))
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
	switch plan.Event {
	case "asking", "resumed":
		if err := s.changePromptState(agent.ID, plan.Event, plan.ThreadID); err != nil {
			return err
		}
		return writeHookResponse(plan, out, drainResult{}, json, standard, s.nowTime())
	case "message-read":
		if err := s.messageRead(agent, plan.MessageID); err != nil {
			return err
		}
		return writeHookResponse(plan, out, drainResult{}, json, standard, s.nowTime())
	case "session-end":
		return s.endSession(agent, plan.ThreadID, plan.Process)
	}
	var h handover
	var err error
	switch plan.Event {
	case "session-start":
		h, err = s.started(agent, plan.KeepSession, plan.KeepStored, plan.ReplaceQueued, plan.Configure)
	case "turn-start":
		h, err = s.turnBegan(agent, plan.Process, plan.ThreadID, plan.TurnPrompt, plan.DeferRead, plan.Configure)
	case "turn-end":
		h, err = s.turnEnded(agent, plan.Process, plan.ThreadID, plan.TurnEnd, plan.Configure)
	default:
		if err := s.refuseForeignAgent(agent); err != nil {
			return err
		}
		return UnknownHookEvent(plan.Event)
	}
	if err != nil {
		return err
	}
	if err := writeHookResponse(plan, out, h.drained, json, standard, s.nowTime()); err != nil {
		h.release(s)
		return err
	}
	return h.settle(s)
}

// endSession marks a Codex thread gone and returns everything it queued to
// stored. An event naming another process, harness, thread or no entry is a
// no-op so a late end from an old runtime cannot end a resumed session.
func (s *Service) endSession(agent store.Agent, thread string, process int) error {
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
	if thread == "" || old.Endpoint != thread {
		return nil
	}
	if process <= 0 || old.ReplacedBy(process) {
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

// messageRead records one queued message read when a harness reports taking it
// into a run. Other queued messages keep their state.
func (s *Service) messageRead(agent store.Agent, msgID string) error {
	if err := s.refuseForeignAgent(agent); err != nil {
		return err
	}
	if msgID == "" {
		return nil
	}
	release, err := s.Store.LockDelivery(agent.ID)
	if err != nil {
		return err
	}
	defer release()
	if _, err := s.Store.Lookup(agent.ID); err != nil {
		if isMissingOrDamaged(err) {
			return nil
		}
		return err
	}
	return s.Store.MarkRead(agent.ID, []string{msgID})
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
func writeHookResponse(plan harness.HookPlan, out io.Writer, drained drainResult, json bool, standard func(io.Writer, []store.Message, []store.Message, bool) error, now time.Time) error {
	if plan.Silent {
		return nil
	}
	if len(drained.Stored) > 0 && isNullDevice(out) {
		return errors.New("hook stdout is the null device: messages cannot be handed over")
	}
	if plan.Response.StopDecision != "" && (plan.TurnEnd == harness.TurnEndHold || plan.Response.NonStop == "") {
		return writeStopDecision(out, plan.Response, drained.Stored, now)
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

func writeStopDecision(w io.Writer, response harness.HookResponse, stored []store.Message, now time.Time) error {
	if len(stored) == 0 {
		if response.EmptyStop == "" {
			return nil
		}
		return writeResponseLine(w, response.EmptyStop)
	}
	texts := make([]string, len(stored))
	for i, msg := range stored {
		texts[i] = envelope.RenderAt(msg.Envelope, msg.Short, now)
	}
	out, err := json.Marshal(hookDecision{Decision: response.StopDecision, Reason: strings.Join(texts, "\n\n")})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(out))
	return err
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

// registerLocked registers the session a hook names. Messages still queued for an
// earlier process return to stored first, so that a crash in between is
// repaired by the next start. A session that goes on keeps the state it had
// recorded. Without a reported model, a start in the same process keeps the
// recorded model and another process leaves it empty. The creator stays with
// the agent until a start reports one.
func (s *Service) registerLocked(agent store.Agent, goesOn, replaceQueued bool) error {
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
		if restarted || replaceQueued {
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
