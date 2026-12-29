// Package recado adapts the core for the Launcher: caller identity, return
// routes and Mailboxes work in process, as does agent state on this machine.
package recado

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/caller"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/relay"
	"github.com/vieitesss/recado/internal/store"
)

const whoamiErr = "recado whoami cannot identify the caller; run recado skill setup and restart the session"

// Whoami returns the caller's recado address.
func Whoami(r caller.Resolver) (addr.Address, error) {
	if _, err := exec.LookPath("recado"); err != nil {
		return addr.Address{}, errors.New("recado is not on PATH; install it and run recado skill setup")
	}
	self, err := r.Whoami()
	if err != nil {
		return addr.Address{}, errors.New(whoamiErr)
	}
	return self, nil
}

// Completed checks caller's mailbox for a completion message from name or
// referencing report without claiming messages, and returns the latest match.
func Completed(ctx context.Context, caller, name, report string) (store.Message, bool) {
	msgs, err := readMailbox(ctx, caller)
	if err != nil {
		return store.Message{}, false
	}
	return latestCompletion(msgs, name, report)
}

// CompletedAfter returns the latest completion for name after the completion
// with full envelope id afterID. It reports false until a later completion arrives.
func CompletedAfter(ctx context.Context, caller, name, report, afterID string) (store.Message, bool) {
	msgs, err := readMailbox(ctx, caller)
	if err != nil {
		return store.Message{}, false
	}
	for i, msg := range msgs {
		if isCompletionFor(msg, name, report) && strings.EqualFold(messageFullID(msg), afterID) {
			return latestCompletion(msgs[i+1:], name, report)
		}
	}
	return store.Message{}, false
}

func latestCompletion(msgs []store.Message, name, report string) (store.Message, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if isCompletionFor(msgs[i], name, report) {
			return msgs[i], true
		}
	}
	return store.Message{}, false
}

// MarkPrinted records msgID read, so that it isn't delivered as well, when r
// runs as owner, whose Mailbox holds it, and it is still stored. Anyone else
// changes nothing, and so does an owner whose harness may not resume it when
// this command ends in the background: the delivery is then what wakes it.
// Call it only once the message was printed.
func MarkPrinted(r caller.Resolver, owner, msgID string) error {
	self, err := r.Whoami()
	if err != nil || !self.IsLocal() {
		return nil // Not owner: no identity here, or an Agent of another Machine.
	}
	st, mailbox, err := openMailbox(owner)
	if err != nil {
		return err
	}
	id, err := st.ResolveMailbox(self.Agent, true)
	if err != nil || id != mailbox {
		return err
	}
	agent, err := st.Lookup(mailbox)
	if err != nil {
		return err
	}
	h, ok := r.Harnesses.Lookup(agent.Harness)
	if !ok || !h.ResumesOnBackgroundExit() {
		return nil
	}
	return st.MarkStoredRead(mailbox, msgID)
}

func isCompletionFor(msg store.Message, name, report string) bool {
	from := msg.Envelope.From.String()
	if from != name && !strings.HasSuffix(from, "/"+name) {
		return false
	}
	return msg.Envelope.Kind == "complete" || (report != "" && msg.Envelope.Meta["report"] == report)
}

var (
	// ErrNoMatchingCompletion reports that no completion from the Subagent matches the reference.
	ErrNoMatchingCompletion = errors.New("no matching completion")
	// ErrAmbiguousCompletion reports that the reference suffix matches more than one message in the mailbox.
	ErrAmbiguousCompletion = errors.New("ambiguous message id")
)

// ResolveCompletion resolves query, a unique envelope id suffix, to the full
// envelope id of a completion from name for report.
func ResolveCompletion(ctx context.Context, caller, name, report, query string) (string, error) {
	msgs, err := readMailbox(ctx, caller)
	if err != nil {
		return "", err
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return "", ErrNoMatchingCompletion
	}
	var found []store.Message
	for _, msg := range msgs {
		if strings.HasSuffix(strings.ToLower(messageFullID(msg)), needle) {
			found = append(found, msg)
		}
	}
	switch len(found) {
	case 0:
		return "", ErrNoMatchingCompletion
	case 1:
		if !isCompletionFor(found[0], name, report) {
			return "", ErrNoMatchingCompletion
		}
		return messageFullID(found[0]), nil
	default:
		return "", ErrAmbiguousCompletion
	}
}

func messageFullID(msg store.Message) string {
	if msg.Envelope.ID != "" {
		return msg.Envelope.ID
	}
	return msg.Short
}

func readMailbox(ctx context.Context, caller string) (msgs []store.Message, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("recado inbox failed: %w", err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, id, err := openMailbox(caller)
	if err != nil {
		return nil, err
	}
	found, err := st.HasMailbox(id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type mailboxResult struct {
		msgs []store.Message
		err  error
	}
	read := make(chan mailboxResult, 1)
	go func() {
		msgs, err := st.Mailbox(id, store.MailboxOptions{ExcludeRead: false, Claim: false, HandOver: false})
		read <- mailboxResult{msgs: msgs, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-read:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result.err != nil {
			return nil, result.err
		}
		return result.msgs, nil
	}
}

// openMailbox returns the store and the id of the Mailbox caller's Address names.
func openMailbox(caller string) (*store.Store, string, error) {
	root, err := store.DefaultRoot()
	if err != nil {
		return nil, "", err
	}
	st := store.At(root)
	a, err := addr.Parse(caller)
	if err != nil {
		return nil, "", err
	}
	if a.Upstream {
		a = addr.Local(a.Agent)
	}
	if !a.IsLocal() {
		return nil, "", fmt.Errorf("%s: machines not supported yet", a)
	}
	id, err := st.ResolveMailbox(a.Agent, true)
	if err != nil {
		return nil, "", err
	}
	return st, id, nil
}

func listAgents(ctx context.Context, machine string) ([]agents.Agent, error) {
	list, _, err := agents.Lister{}.List(ctx, machine, false)
	if err != nil {
		return nil, fmt.Errorf("recado agents failed: %w", err)
	}
	return list, nil
}

func findAgent(list []agents.Agent, name string) (agents.Agent, bool) {
	for _, a := range list {
		if a.Name == name || a.ID == name || a.Address == name || strings.HasSuffix(a.Address, "/"+name) {
			return a, true
		}
	}
	return agents.Agent{}, false
}

// AgentStateChecked checks name's state in the agent listing for machine and
// reports query failures separately from a successful listing without name.
func AgentStateChecked(ctx context.Context, name, machine string) (string, bool, error) {
	list, err := listAgents(ctx, machine)
	if err != nil {
		return "", false, err
	}
	a, ok := findAgent(list, name)
	if !ok {
		return "", false, nil
	}
	return a.State, true, nil
}

// OpenReturnRoute enrolls callerAddr as a Sender for machine so the local Relay
// carries the Subagent's reply back, starting the Relay when none runs.
func OpenReturnRoute(machine string, callerAddr addr.Address) error {
	r, err := relay.Default()
	if err != nil {
		return err
	}
	machines := r.Delivery.Machines
	if _, err := machines.Lookup(machine); err != nil {
		return err
	}
	self, err := machines.SelfID()
	if err != nil {
		return err
	}
	if !callerAddr.Upstream || callerAddr.Machine != self {
		return fmt.Errorf("%w for remote send: %s", deliver.ErrNonLocalSender, callerAddr)
	}
	return r.Enroll(machine, callerAddr.Agent)
}
