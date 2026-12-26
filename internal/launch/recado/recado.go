// Package recado wraps the recado CLI for caller identity, inbox completion, agent idle, and opening the return route.
package recado

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/launch/util"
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

type inboxMessage struct {
	Short    string `json:"short"`
	Envelope struct {
		ID   string `json:"id"`
		From string `json:"from"`
		Kind string `json:"kind"`
		Meta struct {
			Report string `json:"report"`
		} `json:"meta"`
	} `json:"envelope"`
}

type inboxResponse struct {
	Messages []inboxMessage `json:"messages"`
}

type agentsResponse struct {
	Agents []struct {
		ID      string `json:"id"`
		Address string `json:"address"`
		Name    string `json:"name"`
		State   string `json:"state"`
	} `json:"agents"`
}

// Completed checks `recado inbox --peek --all --as <caller> --json` for a completion
// message from name or referencing report without claiming messages, and
// returns the latest match's short id.
func Completed(ctx context.Context, caller, name, report string) (string, bool) {
	out, err := inboxOutput(ctx, caller)
	if err != nil {
		return "", false
	}
	return inboxComplete(out, name, report)
}

// CompletedAfter returns the latest completion for name after the completion
// with full envelope id afterID. It reports false until a later completion arrives.
func CompletedAfter(ctx context.Context, caller, name, report, afterID string) (string, bool) {
	out, err := inboxOutput(ctx, caller)
	if err != nil {
		return "", false
	}
	id, matched, found := inboxCompleteAfter(out, name, report, afterID)
	if !found {
		return "", false
	}
	return id, matched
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
	out, err := inboxOutput(ctx, caller)
	if err != nil {
		return "", err
	}
	var resp inboxResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("cannot read recado inbox output: %v", err)
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return "", ErrNoMatchingCompletion
	}
	var found []inboxMessage
	for _, msg := range resp.Messages {
		if strings.HasSuffix(strings.ToLower(messageFullID(msg)), needle) {
			found = append(found, msg)
		}
	}
	switch len(found) {
	case 0:
		return "", ErrNoMatchingCompletion
	case 1:
		if !found[0].isCompletionFor(name, report) {
			return "", ErrNoMatchingCompletion
		}
		return messageFullID(found[0]), nil
	default:
		return "", ErrAmbiguousCompletion
	}
}

func messageFullID(msg inboxMessage) string {
	if msg.Envelope.ID != "" {
		return msg.Envelope.ID
	}
	return msg.Short
}

func inboxOutput(ctx context.Context, caller string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "recado", "inbox", "--peek", "--all", "--as", inboxCaller(caller), "--json").Output()
	if err != nil {
		detail := err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(bytes.TrimSpace(exitErr.Stderr)) > 0 {
			detail = util.FirstNonEmptyLine(string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("recado inbox failed: %s", detail)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, errors.New("recado inbox returned no output")
	}
	return out, nil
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

func inboxComplete(raw []byte, name, report string) (string, bool) {
	id, matched, _ := inboxCompleteAfter(raw, name, report, "")
	return id, matched
}

func inboxCompleteAfter(raw []byte, name, report, after string) (string, bool, bool) {
	var resp inboxResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", false, false
	}
	if after == "" {
		var id string
		matched := false
		for _, msg := range resp.Messages {
			if msg.isCompletionFor(name, report) {
				id = msg.Short
				matched = true
			}
		}
		return id, matched, true
	}
	anchor := -1
	for i, msg := range resp.Messages {
		if msg.isCompletionFor(name, report) && strings.EqualFold(messageFullID(msg), after) {
			anchor = i
			break
		}
	}
	if anchor == -1 {
		return "", false, false
	}
	var id string
	matched := false
	for _, msg := range resp.Messages[anchor+1:] {
		if msg.isCompletionFor(name, report) {
			id = msg.Short
			matched = true
		}
	}
	return id, matched, true
}

func (m inboxMessage) isCompletionFor(name, report string) bool {
	from := m.Envelope.From
	if from != name && !strings.HasSuffix(from, "/"+name) {
		return false
	}
	return m.Envelope.Kind == "complete" || (report != "" && m.Envelope.Meta.Report == report)
}

// Registered checks whether name appears in `recado agents --json` for host.
// Unlike Idle, it reports a failure of the query itself instead of treating it as absent.
func Registered(ctx context.Context, name, host string) (bool, error) {
	args := []string{"agents", "--json"}
	if host != "" && host != "local" {
		args = append(args, "--machine", host)
	}
	cmd := exec.CommandContext(ctx, "recado", args...)
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil
	}
	if err != nil {
		detail := err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(bytes.TrimSpace(exitErr.Stderr)) > 0 {
			detail = util.FirstNonEmptyLine(string(exitErr.Stderr))
		}
		return false, fmt.Errorf("recado agents failed: %s", detail)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return false, errors.New("recado agents returned no output")
	}
	var resp agentsResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, fmt.Errorf("cannot read recado agents output: %v", err)
	}
	for _, a := range resp.Agents {
		if a.Name == name || a.ID == name || a.Address == name || strings.HasSuffix(a.Address, "/"+name) {
			return true, nil
		}
	}
	return false, nil
}

// Idle checks `recado agents --json` for whether name's state is "idle".
func Idle(ctx context.Context, name, host string) bool {
	args := []string{"agents", "--json"}
	if host != "" && host != "local" {
		args = append(args, "--machine", host)
	}
	out, err := exec.CommandContext(ctx, "recado", args...).Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return false
	}
	return agentIdle(out, name)
}

// AgentStateChecked checks `recado agents --json` for name's state and reports
// query failures separately from a successful listing without name.
func AgentStateChecked(ctx context.Context, name, host string) (string, bool, error) {
	args := []string{"agents", "--json"}
	if host != "" && host != "local" {
		args = append(args, "--machine", host)
	}
	cmd := exec.CommandContext(ctx, "recado", args...)
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil
	}
	if err != nil {
		detail := err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(bytes.TrimSpace(exitErr.Stderr)) > 0 {
			detail = util.FirstNonEmptyLine(string(exitErr.Stderr))
		}
		return "", false, fmt.Errorf("recado agents failed: %s", detail)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return "", false, errors.New("recado agents returned no output")
	}
	var resp agentsResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", false, fmt.Errorf("cannot read recado agents output: %v", err)
	}
	for _, a := range resp.Agents {
		if a.Name == name || a.ID == name || a.Address == name || strings.HasSuffix(a.Address, "/"+name) {
			return a.State, true, nil
		}
	}
	return "", false, nil
}

// AgentState checks `recado agents --json` for name's state and whether it is registered.
func AgentState(ctx context.Context, name, host string) (string, bool) {
	state, found, err := AgentStateChecked(ctx, name, host)
	if err != nil {
		return "", false
	}
	return state, found
}

func agentState(raw []byte, name string) (string, bool) {
	var resp agentsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", false
	}
	for _, a := range resp.Agents {
		if a.Name == name || a.ID == name || a.Address == name || strings.HasSuffix(a.Address, "/"+name) {
			return a.State, true
		}
	}
	return "", false
}

func agentIdle(raw []byte, name string) bool {
	state, ok := agentState(raw, name)
	return ok && state == "idle"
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
