// Package recado wraps the recado CLI for caller identity and opening the
// return route, and reads Mailboxes and agent state from the core in process.
package recado

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/launch/util"
	"github.com/vieitesss/recado/internal/store"
)

const (
	whoamiErr = "recado whoami cannot identify the caller; run recado skill setup and restart the session"

	upstreamScheme = "recado+upstream://"
)

// Whoami returns the caller's recado address.
func Whoami(ctx context.Context) (string, error) {
	if _, err := exec.LookPath("recado"); err != nil {
		return "", errors.New("recado is not on PATH; install it and run recado skill setup")
	}
	out, err := exec.CommandContext(ctx, "recado", "whoami").Output()
	if err != nil {
		return "", errors.New(whoamiErr)
	}
	caller := strings.TrimSpace(string(out))
	if caller == "" {
		return "", errors.New(whoamiErr)
	}
	return caller, nil
}

// WhoamiUpstream returns the address an agent on another machine replies to the
// caller at, which carries this installation's permanent id.
func WhoamiUpstream(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "recado", "whoami", "--upstream").Output()
	if err != nil {
		detail := err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(bytes.TrimSpace(exitErr.Stderr)) > 0 {
			detail = string(bytes.TrimSpace(exitErr.Stderr))
		}
		return "", fmt.Errorf("recado whoami --upstream cannot give the caller's return address: %s", detail)
	}
	upstream := strings.TrimSpace(string(out))
	if !strings.HasPrefix(upstream, upstreamScheme) {
		return "", fmt.Errorf("recado whoami --upstream returned an unusable address: %s", upstream)
	}
	return upstream, nil
}

// Completed checks caller's mailbox for a completion message from name or
// referencing report without claiming messages, and returns the latest match's
// short id.
func Completed(ctx context.Context, caller, name, report string) (string, bool) {
	msgs, err := mailboxMessages(ctx, caller)
	if err != nil {
		return "", false
	}
	id, matched, _ := completeAfter(msgs, name, report, "")
	return id, matched
}

// CompletedAfter returns the latest completion for name after the completion
// with full envelope id afterID. It reports false until a later completion arrives.
func CompletedAfter(ctx context.Context, caller, name, report, afterID string) (string, bool) {
	msgs, err := mailboxMessages(ctx, caller)
	if err != nil {
		return "", false
	}
	id, matched, found := completeAfter(msgs, name, report, afterID)
	if !found {
		return "", false
	}
	return id, matched
}

func completeAfter(msgs []store.Message, name, report, after string) (string, bool, bool) {
	if after == "" {
		var id string
		matched := false
		for _, msg := range msgs {
			if isCompletionFor(msg, name, report) {
				id = msg.Short
				matched = true
			}
		}
		return id, matched, true
	}
	anchor := -1
	for i, msg := range msgs {
		if isCompletionFor(msg, name, report) && strings.EqualFold(messageFullID(msg), after) {
			anchor = i
			break
		}
	}
	if anchor == -1 {
		return "", false, false
	}
	var id string
	matched := false
	for _, msg := range msgs[anchor+1:] {
		if isCompletionFor(msg, name, report) {
			id = msg.Short
			matched = true
		}
	}
	return id, matched, true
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
	msgs, err := mailboxMessages(ctx, caller)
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

func mailboxMessages(ctx context.Context, caller string) ([]store.Message, error) {
	msgs, err := readMailbox(ctx, caller)
	if err != nil {
		return nil, fmt.Errorf("recado inbox failed: %w", err)
	}
	return msgs, nil
}

func readMailbox(ctx context.Context, caller string) ([]store.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := store.DefaultRoot()
	if err != nil {
		return nil, err
	}
	st := store.At(root)
	a, err := addr.Parse(inboxCaller(caller))
	if err != nil {
		return nil, err
	}
	if !a.IsLocal() {
		return nil, fmt.Errorf("%s: machines not supported yet", a)
	}
	id, err := mailboxID(st, a.Agent)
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

// mailboxID resolves caller's mailbox the way `recado inbox --as ADDR` does:
// the caller's own mailbox is always readable, and an exact mailbox id wins
// over a name that resolves to another agent.
func mailboxID(st *store.Store, id string) (string, error) {
	ag, err := st.ResolveRecipient(id)
	if err == nil {
		if ag.ID == id {
			return id, nil
		}
		found, statErr := st.HasMailbox(id)
		if found && statErr == nil {
			return id, nil
		}
		return ag.ID, nil
	}
	if errors.Is(err, store.ErrUnknownAgent) || errors.Is(err, store.ErrAmbiguousName) {
		return id, nil
	}
	return "", err
}

func inboxCaller(caller string) string {
	rest, ok := strings.CutPrefix(caller, upstreamScheme)
	if !ok {
		return caller
	}
	if _, id, ok := strings.Cut(rest, "/"); ok && id != "" {
		return "recado://local/" + id
	}
	return caller
}

func listAgents(ctx context.Context, host string) ([]agents.Agent, error) {
	list, _, err := agents.Lister{}.ListContext(ctx, host, false)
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

// Registered checks whether name appears in the agent listing for host.
// Unlike Idle, it reports a failure of the query itself instead of treating it as absent.
func Registered(ctx context.Context, name, host string) (bool, error) {
	list, err := listAgents(ctx, host)
	if err != nil {
		return false, err
	}
	_, found := findAgent(list, name)
	return found, nil
}

// Idle checks whether name's state in the agent listing for host is "idle".
func Idle(ctx context.Context, name, host string) bool {
	list, err := listAgents(ctx, host)
	if err != nil {
		return false
	}
	a, ok := findAgent(list, name)
	return ok && a.State == "idle"
}

// AgentStateChecked checks name's state in the agent listing for host and
// reports query failures separately from a successful listing without name.
func AgentStateChecked(ctx context.Context, name, host string) (string, bool, error) {
	list, err := listAgents(ctx, host)
	if err != nil {
		return "", false, err
	}
	a, ok := findAgent(list, name)
	if !ok {
		return "", false, nil
	}
	return a.State, true, nil
}

const returnRouteMessage = "Return route open. This is not a reply to any question. Carry on with your brief."

// OpenReturnRoute sends the message that opens the return route to address and returns the error output's first non-empty line.
func OpenReturnRoute(ctx context.Context, address string) error {
	out, err := exec.CommandContext(ctx, "recado", "send", address, returnRouteMessage).CombinedOutput()
	if err == nil {
		return nil
	}
	line := util.FirstNonEmptyLine(string(out))
	if line == "" {
		line = err.Error()
	}
	return errors.New(line)
}
