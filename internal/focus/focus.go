// Package focus makes the owner's Rex app show a local agent's terminal.
package focus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/vieitesss/recado/internal/rexcli"
)

const rexWaitDelay = 100 * time.Millisecond

// rexTimeout bounds each rex call; tests shorten it.
var rexTimeout = 10 * time.Second

// ErrRexMissing reports that rex is not installed.
var ErrRexMissing = errors.New("rex is not installed")

// errRexTimeout reports that a rex call did not finish within the limit.
var errRexTimeout = errors.New("rex did not answer within the time limit")

// Target is the local agent focus should show.
type Target struct {
	ID    string
	Name  string
	Block string
}

// Result names what focus changed in Rex.
type Result struct {
	Agent   string
	Name    string
	Block   string
	Session string
	Client  string
}

// Runner runs rex with args and returns its stdout, stderr and the run error.
// A nil Runner runs the rex command on PATH, with a timeout and without
// starting a server.
type Runner func(args ...string) (stdout, stderr []byte, err error)

var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// Clean removes control characters from text before recado prints it.
func Clean(s string) string {
	s = ansiEscape.ReplaceAllString(s, "")
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			if r == '\n' || r == '\r' || r == '\t' {
				b.WriteByte(' ')
			}
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// Jump focuses target's Rex block and makes the agent's Rex app show its
// session. It only inspects, selects a session and focuses a block; it never
// starts, closes, types into or messages anything, and never starts a server.
func Jump(ctx context.Context, target Target, rexClient string, run Runner) (Result, error) {
	if target.Block == "" {
		return Result{}, fmt.Errorf("agent %s has no recorded Rex block", targetLabel(target))
	}
	if run == nil {
		run = pathRunner(ctx)
	}
	out, stderr, err := run("--autostart=false", "block", "inspect", "--json", "-s", target.Block, "--", target.Block)
	if err != nil {
		return Result{}, inspectError(target, out, stderr, err)
	}
	var info struct {
		SessionID string `json:"session_id"`
		Block     struct {
			WindowID string `json:"window_id"`
		} `json:"block"`
	}
	if json.Unmarshal(out, &info) != nil || info.SessionID == "" {
		return Result{}, fmt.Errorf("cannot read Rex block inspect output for %s", targetLabel(target))
	}

	clients, err := listClients(run)
	if err != nil {
		return Result{}, err
	}
	apps := make([]client, 0, len(clients))
	for _, c := range clients {
		if c.Info.Kind == "app" {
			apps = append(apps, c)
		}
	}
	if len(apps) == 0 {
		return Result{}, errors.New("no Rex app is connected")
	}
	clientID, err := chooseApp(apps, info.SessionID, rexClient)
	if err != nil {
		return Result{}, err
	}

	selectArgs := []string{
		"--autostart=false", "-C", clientID, "do", "session.select", "session_id=" + info.SessionID,
	}
	if info.Block.WindowID != "" {
		selectArgs = append(selectArgs, "window_id="+info.Block.WindowID)
	}
	out, stderr, err = run(selectArgs...)
	if err != nil {
		if errors.Is(err, ErrRexMissing) {
			return Result{}, ErrRexMissing
		}
		if errors.Is(err, errRexTimeout) {
			return Result{}, errRexTimeout
		}
		detail := detailOf(out, stderr)
		if detail == "" {
			detail = "rex app refused the action"
		}
		return Result{}, errors.New(detail)
	}

	out, stderr, err = run("--autostart=false", "block", "focus", "-s", target.Block, "--", target.Block)
	if err != nil {
		err = inspectError(target, out, stderr, err)
		if errors.Is(err, ErrRexMissing) {
			return Result{}, err
		}
		return Result{}, fmt.Errorf("%s; the Rex app now shows the agent's session", err)
	}
	return Result{
		Agent:   Clean(target.ID),
		Name:    Clean(target.Name),
		Block:   Clean(target.Block),
		Session: Clean(info.SessionID),
		Client:  Clean(clientID),
	}, nil
}

type client struct {
	ClientID   string   `json:"client_id"`
	Info       info     `json:"info"`
	SessionIDs []string `json:"session_ids"`
}

type info struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func listClients(run Runner) ([]client, error) {
	out, stderr, err := run("--autostart=false", "client", "ls", "--json")
	if err != nil {
		return nil, callError(out, stderr, err)
	}
	var doc struct {
		Clients []client `json:"clients"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil, errors.New("cannot read Rex client ls output")
	}
	return doc.Clients, nil
}

func chooseApp(apps []client, sessionID, rexClient string) (string, error) {
	if len(apps) == 1 {
		if apps[0].ClientID == "" {
			return "", errors.New("rex app has no client id")
		}
		return apps[0].ClientID, nil
	}
	var attached []client
	for _, app := range apps {
		for _, id := range app.SessionIDs {
			if id == sessionID {
				attached = append(attached, app)
				break
			}
		}
	}
	if len(attached) == 1 && attached[0].ClientID != "" {
		return attached[0].ClientID, nil
	}
	if rexClient != "" {
		return rexClient, nil
	}
	listed := make([]string, 0, len(apps))
	for _, app := range apps {
		listed = append(listed, appLabel(app))
	}
	return "", fmt.Errorf("several Rex apps are connected; set REX_CLIENT to choose one: %s", strings.Join(listed, ", "))
}

func appLabel(c client) string {
	id := Clean(c.ClientID)
	name := Clean(c.Info.Name)
	switch {
	case name != "" && name != id:
		return fmt.Sprintf("%s (%s)", name, id)
	case name != "":
		return name
	default:
		return id
	}
}

func inspectError(target Target, stdout, stderr []byte, err error) error {
	if errors.Is(err, ErrRexMissing) {
		return ErrRexMissing
	}
	if errors.Is(err, errRexTimeout) {
		return errRexTimeout
	}
	detail := detailOf(stdout, stderr)
	if blockNotFound(detail) {
		return fmt.Errorf("agent %s's Rex block no longer exists", targetLabel(target))
	}
	if detail == "" {
		detail = "rex failed"
	}
	return fmt.Errorf("rex server does not answer: %s", detail)
}

func callError(stdout, stderr []byte, err error) error {
	if errors.Is(err, ErrRexMissing) {
		return ErrRexMissing
	}
	if errors.Is(err, errRexTimeout) {
		return errRexTimeout
	}
	detail := detailOf(stdout, stderr)
	if detail == "" {
		detail = "rex failed"
	}
	return fmt.Errorf("rex server does not answer: %s", detail)
}

func blockNotFound(detail string) bool {
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "block") && strings.Contains(lower, "not found")
}

func detailOf(stdout, stderr []byte) string {
	s := Clean(string(stderr))
	if s == "" {
		s = Clean(string(stdout))
	}
	return strings.TrimSpace(strings.TrimPrefix(s, "Error:"))
}

func targetLabel(t Target) string {
	label := Clean(t.Name)
	if label == "" {
		label = Clean(t.ID)
	}
	return label
}

func pathRunner(ctx context.Context) Runner {
	return func(args ...string) ([]byte, []byte, error) {
		path, err := exec.LookPath("rex")
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrRexMissing, err)
		}
		ctx, cancel := context.WithTimeout(ctx, rexTimeout)
		defer cancel()
		cmd := rexcli.Command(ctx, path, args...)
		cmd.WaitDelay = rexWaitDelay
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err = cmd.Run()
		if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
			err = nil
		}
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = errRexTimeout
		}
		return stdout.Bytes(), stderr.Bytes(), err
	}
}
