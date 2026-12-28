package main

import (
	"errors"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/store"
)

func (a *app) newHookCmd() *cobra.Command {
	var options harness.HookRequest
	cmd := &cobra.Command{
		Use:    "hook HARNESS EVENT",
		Short:  "Record a harness lifecycle event",
		Hidden: true,
		Long: `Convert a harness lifecycle event into recado state. Harness shims call it.

session-start registers the agent and drains its mailbox, recording the
--endpoint the harness accepts pushed messages on; turn-start records busy and
marks messages delivered this turn read; turn-end records idle and drains.
message-read records one queued message read when the harness reports taking
it into a run, naming it with --message.
Drain output is what recado could not hand over itself: the shim delivers
those messages as user turns.

--store keeps what a session start cannot hand over for the end of the next
turn. --hold returns the waiting messages as the decision that starts a new
turn, because a turn-end hook runs inside the turn it would push into.`,
		Args: cobra.ExactArgs(2),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			h, ok := a.Harnesses.Lookup(args[0])
			if !ok {
				return usagef("unknown harness %q", args[0])
			}
			options.Event, options.Input, options.Env = args[1], cmd.InOrStdin(), os.Environ()
			err := a.runHook(cmd, h, options)
			if err == nil {
				return nil
			}
			if policy, ok := h.(harness.HookFailurePolicy); ok && policy.IgnoreFailure(options.Event) {
				// These hooks only observe a prompt; a failure must not block the
				// harness's prompt or the tool call that ended it.
				return nil
			}
			if hooks, ok := h.(harness.Hooks); ok && hooks.FailOpen() {
				return exitError{1, err}
			}
			return err
		}),
	}
	cmd.Flags().String("endpoint", "", "where the harness accepts pushed messages")
	cmd.Flags().BoolVar(&options.Store, "store", false, "keep what this event cannot hand over for the next turn end (session-start)")
	cmd.Flags().BoolVar(&options.Hold, "hold", false, "return the waiting messages as the stop decision instead of pushing (turn-end)")
	cmd.Flags().StringVar(&options.Model, "model", "", "model the harness is running (shims that report it)")
	cmd.Flags().StringVar(&options.MessageID, "message", "", "the queued message this event read (message-read)")
	cmd.Flags().BoolVar(&options.Launched, "launched", false, "this session was started by a launcher (shims that overwrite the launcher pair)")
	cmd.Flags().StringVar(&options.CWD, "cwd", "", "the session's directory (session-start)")
	cmd.Flags().BoolVar(&options.Moved, "moved", false, "the session moved and goes on in another directory (session-start)")
	return cmd
}

func (a *app) runHook(cmd *cobra.Command, h harness.Harness, req harness.HookRequest) error {
	plan := harness.DefaultHook(req)
	if hooks, ok := h.(harness.Hooks); ok {
		var err error
		plan, err = hooks.PrepareHook(req)
		if err != nil {
			return err
		}
	}
	if plan.Ignore {
		return nil
	}
	id, err := a.hookAgent(h, plan.AgentID)
	if err != nil {
		return err
	}
	reg := a.registry(h, id)
	reg.Model = req.Model
	reg.LaunchedBy = (harness.Identity{Harnesses: a.Harnesses, Env: req.Env}).LaunchedBy(req.Launched)
	if reg.Endpoint, err = cmd.Flags().GetString("endpoint"); err != nil {
		return err
	}
	if plan.Process == 0 {
		if _, ok := h.(harness.Hooks); !ok {
			plan.Process = reg.PID
		}
	}
	// Delivery calls Configure only to register the agent, without its delivery lock.
	configure := plan.Configure
	plan.Configure = func(agent *store.Agent) error {
		a.rex.Record(cmd.Context(), agent)
		if configure == nil {
			return nil
		}
		return configure(agent)
	}
	svc, err := a.service()
	if err != nil {
		return err
	}
	err = svc.Hook(reg, plan, cmd.OutOrStdout(), jsonFlag(cmd), func(w io.Writer, pushed, stored []store.Message, json bool) error {
		return printDrainedAt(w, pushed, stored, json, a.nowTime())
	})
	var unknown deliver.UnknownHookEvent
	if errors.As(err, &unknown) {
		return usage(deliver.UnknownHookEvent(req.Event))
	}
	if err != nil {
		return err
	}
	if plan.Event != "session-start" && plan.Event != "session-end" {
		if err := recordHookModel(svc, h, id, hookModel(h, req), plan.Process); err != nil {
			return err
		}
	}
	if plan.Event == "session-start" {
		a.relayFor(svc).EnrollConfigured(id)
		a.startPeerListenerIfWanted(svc.Store, svc.Machines)
	}
	return nil
}

func (a *app) hookAgent(h harness.Harness, fallback string) (string, error) {
	id, err := (harness.Identity{Harnesses: a.Harnesses, Env: os.Environ()}).HookAgent(h, fallback)
	if err != nil {
		return "", usage(err)
	}
	return id, nil
}

func printDrained(w io.Writer, pushed, stored []store.Message, json bool) error {
	return printDrainedAt(w, pushed, stored, json, time.Now())
}

func printDrainedAt(w io.Writer, pushed, stored []store.Message, json bool, now time.Time) error {
	messages := make([]message, len(stored))
	for i, msg := range stored {
		messages[i] = viewMessage(msg, now)
	}
	if json {
		shorts := make([]string, len(pushed))
		for i, msg := range pushed {
			shorts[i] = msg.Short
		}
		return printJSON(w, struct {
			Pushed []string  `json:"pushed"`
			Stored []message `json:"pending"`
		}{shorts, messages})
	}
	return printMessages(w, messages)
}
