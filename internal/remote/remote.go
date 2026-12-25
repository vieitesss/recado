// Package remote runs recado operations on configured Machines over their
// transport.
package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

// ErrRemoteUsage means remote recado rejected an address or other input.
var ErrRemoteUsage = errors.New("remote recado rejected input")

// Client runs recado operations on Machines from a machine registry.
type Client struct {
	Machines *machine.Registry
}

func (c Client) command(machineName string, args ...string) (*exec.Cmd, error) {
	return c.commandContext(context.Background(), machineName, args...)
}

func (c Client) commandContext(ctx context.Context, machineName string, args ...string) (*exec.Cmd, error) {
	if c.Machines == nil {
		return nil, fmt.Errorf("machine registry not configured")
	}
	m, err := c.Machines.Lookup(machineName)
	if err != nil {
		return nil, err
	}
	prefix := c.Machines.Kinds[m.Kind](m.Target)
	if len(prefix) == 0 {
		return nil, fmt.Errorf("empty command prefix for machine %q", machineName)
	}
	argv := append(append([]string{}, prefix[1:]...), "recado")
	argv = append(argv, args...)
	return exec.CommandContext(ctx, prefix[0], argv...), nil
}

func run(machineName string, cmd *exec.Cmd, stdin []byte, attachments bool) ([]byte, error) {
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, failure(machineName, err, stderr.String(), attachments)
	}
	return out, nil
}

// failure reports a failed operation on machine: recado missing there, the
// remote rejecting the input, or the transport itself failing. Every
// command sent over a machine transport says it the same way.
func failure(machineName string, err error, stderr string, attachments bool) error {
	detail := strings.TrimSpace(stderr)
	var exit *exec.ExitError
	if (errors.As(err, &exit) && exit.ExitCode() == 127) || (strings.Contains(detail, "recado") && (strings.Contains(detail, "executable file not found") || strings.Contains(detail, "command not found") || strings.Contains(detail, "not found"))) {
		return fmt.Errorf("machine %q: recado is not installed or not on PATH: %s", machineName, detail)
	}
	if errors.As(err, &exit) && exit.ExitCode() == 2 {
		if attachments && strings.Contains(detail, "unknown flag: --attachments") {
			return fmt.Errorf("update recado on %s", machineName)
		}
		return fmt.Errorf("%w on machine %q: %s", ErrRemoteUsage, machineName, detail)
	}
	if detail != "" {
		return fmt.Errorf("machine %q transport failed: %w: %s", machineName, err, detail)
	}
	return fmt.Errorf("machine %q transport failed: %w", machineName, err)
}

// InvalidResponse reports that what machine answered to operation is unusable
// because of cause.
func InvalidResponse(machineName, operation string, cause error) error {
	return fmt.Errorf("machine %q: invalid %s response: %w", machineName, operation, cause)
}

func decode(machineName, operation string, data []byte, out any) error {
	if err := json.Unmarshal(data, out); err != nil {
		return InvalidResponse(machineName, operation, err)
	}
	return nil
}

// Delivered is one delivered Envelope as recado's --json output reports it. To
// is the recipient as addressed on the machine that printed it.
type Delivered struct {
	ID     string `json:"id"`
	Short  string `json:"short"`
	To     string `json:"to"`
	Pushed bool   `json:"pushed"`
	Gone   bool   `json:"gone,omitempty"`
}

// DeliverResponse is what `recado deliver --json` prints.
type DeliverResponse struct {
	Delivered []Delivered `json:"delivered"`
}

// Deliver sends env to machine as the local agent in from and checks the
// response names the same Envelope and a local recipient.
func (c Client) Deliver(env envelope.Envelope, from, to addr.Address) (Delivered, error) {
	machineName := to.Machine
	hasAttachments := len(env.Attachments) > 0
	args := []string{"deliver", "--json"}
	if hasAttachments {
		args = append(args, "--attachments")
	}
	cmd, err := c.command(machineName, args...)
	if err != nil {
		return Delivered{}, err
	}
	self, err := c.Machines.SelfID()
	if err != nil {
		return Delivered{}, fmt.Errorf("installation id: %w", err)
	}
	wire := env
	upstream := addr.Address{Machine: self, Agent: from.Agent, Upstream: true}
	wire.From = upstream
	wire.To = addr.Local(to.Agent)
	if hasAttachments {
		wire.Attachments = make([]envelope.Attachment, len(env.Attachments))
		for i, a := range env.Attachments {
			wire.Attachments[i] = envelope.Attachment{Name: a.Name, Data: a.Data}
		}
	}
	line, err := wire.Line()
	if err != nil {
		return Delivered{}, err
	}
	out, err := run(machineName, cmd, line, hasAttachments)
	if err != nil {
		return Delivered{}, err
	}
	var response DeliverResponse
	if err := decode(machineName, "deliver", out, &response); err != nil {
		return Delivered{}, err
	}
	if len(response.Delivered) != 1 {
		return Delivered{}, fmt.Errorf("machine %q: invalid deliver response", machineName)
	}
	r := response.Delivered[0]
	if r.ID != env.ID || r.Short == "" {
		return Delivered{}, fmt.Errorf("machine %q: invalid deliver response", machineName)
	}
	if delivered, err := addr.Parse(r.To); err != nil || !delivered.IsLocal() {
		return Delivered{}, fmt.Errorf("machine %q: invalid deliver response", machineName)
	}
	return r, nil
}

// Validate reports whether machine is configured and its transport has a
// command prefix.
func (c Client) Validate(machineName string) error {
	_, err := c.command(machineName)
	return err
}

// Stream is a running remote recado operation whose stdout is consumed.
type Stream struct {
	Stdout io.ReadCloser
	close  func()
}

// How long Close waits, once the command is dead, for another process that
// still holds its stderr: an ssh ControlMaster outlives the connection that
// started it.
const streamWaitDelay = 500 * time.Millisecond

// Close kills the remote command and waits for it.
func (s *Stream) Close() {
	if s.close != nil {
		s.close()
	}
}

// oldFlagRejection is what a recado that predates the outbox --attachments
// flag prints before exiting 2.
var oldFlagRejection = []string{"unknown flag: --attachments", "recado: unknown flag: --attachments"}

// stderrQuiet is how long stderr waits with no new output before it is passed
// on, so a slow connection still logs what it printed while it runs.
const stderrQuiet = 500 * time.Millisecond

// heldStderr holds stderr while it could be a rejected old-flag attempt, and
// passes it on once stdout has produced something, the command stopped, or it
// has been quiet long enough to be a slow connection.
type heldStderr struct {
	mu       sync.Mutex
	out      io.Writer
	buf      bytes.Buffer
	released bool
	found    bool
	timer    *time.Timer
}

func oldFlagLine(p []byte) bool {
	for _, line := range bytes.Split(p, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		for _, want := range oldFlagRejection {
			if string(line) == want {
				return true
			}
		}
	}
	return false
}

func (h *heldStderr) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		if oldFlagLine(p) {
			h.found = true
		}
		return h.out.Write(p)
	}
	h.buf.Write(p)
	if h.timer == nil {
		h.timer = time.AfterFunc(stderrQuiet, h.quiet)
	} else {
		h.timer.Reset(stderrQuiet)
	}
	return len(p), nil
}

func (h *heldStderr) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	if !h.released {
		h.released = true
		_, _ = h.out.Write(h.buf.Bytes())
		h.buf = bytes.Buffer{}
	}
}

func (h *heldStderr) quiet() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.timer = nil
	if oldFlagLine(h.buf.Bytes()) {
		return
	}
	h.released = true
	_, _ = h.out.Write(h.buf.Bytes())
	h.buf = bytes.Buffer{}
}

func (h *heldStderr) oldFlag(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	if !h.released {
		h.found = oldFlagLine(h.buf.Bytes())
	}
	if !h.found {
		return false
	}
	h.released, h.found = true, true
	h.buf = bytes.Buffer{}
	return true
}

type releaseOnWrite struct {
	w    io.Writer
	held *heldStderr
}

func (r *releaseOnWrite) Write(p []byte) (int, error) {
	if r.held != nil {
		r.held.release()
		r.held = nil
	}
	return r.w.Write(p)
}

// OutboxStream starts recado outbox --follow on machine for the Upstream
// names this machine goes by, streaming JSON frames from stdout and writing
// remote stderr to stderr. The last name wins on a remote recado that reads
// only one --host, so callers put the installation id last. When an older
// recado rejects --attachments, it retries once without the flag.
func (c Client) OutboxStream(ctx context.Context, machineName string, names []string, after int64, stderr io.Writer) (*Stream, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	ctx, cancel := context.WithCancel(ctx)
	start := func(withAttachments bool) (*exec.Cmd, *os.File, *heldStderr, error) {
		args := []string{"outbox", "--follow"}
		if withAttachments {
			args = append(args, "--attachments")
		}
		for _, name := range names {
			args = append(args, "--host", name)
		}
		cmd, err := c.commandContext(ctx, machineName, append(args, "--after", strconv.FormatInt(after, 10), "--json")...)
		if err != nil {
			return nil, nil, nil, err
		}
		out, writeEnd, err := os.Pipe()
		if err != nil {
			return nil, nil, nil, err
		}
		cmd.Stderr, cmd.Stdout, cmd.WaitDelay = stderr, writeEnd, streamWaitDelay
		var held *heldStderr
		if withAttachments {
			held = &heldStderr{out: stderr}
			cmd.Stderr = held
		}
		if err := cmd.Start(); err != nil {
			_ = out.Close()
			_ = writeEnd.Close()
			return nil, nil, nil, err
		}
		_ = writeEnd.Close()
		return cmd, out, held, nil
	}
	cmd, stdout, held, err := start(true)
	if err != nil {
		cancel()
		return nil, err
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	stopCtx := context.AfterFunc(ctx, func() { _ = pw.Close() })
	go func() {
		defer stopCtx()
		defer cancel()
		defer close(done)
		defer pw.Close()
		for {
			n, copyErr := io.Copy(&releaseOnWrite{w: pw, held: held}, stdout)
			_ = stdout.Close()
			waitErr := cmd.Wait()
			if held != nil && n == 0 && held.oldFlag(waitErr) {
				nextCmd, nextOut, _, err := start(false)
				if err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				cmd, stdout, held = nextCmd, nextOut, nil
				continue
			}
			if held != nil {
				held.release()
			}
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
			}
			return
		}
	}()
	return &Stream{Stdout: pr, close: func() { cancel(); _ = pw.Close(); <-done }}, nil
}

// Agents runs `recado agents --json` on machine, with --all when withGone, and
// decodes what it prints into out. The caller checks the values out then holds.
func (c Client) Agents(machineName string, withGone bool, out any) error {
	args := []string{"agents", "--json"}
	if withGone {
		args = append(args, "--all")
	}
	cmd, err := c.command(machineName, args...)
	if err != nil {
		return err
	}
	data, err := run(machineName, cmd, nil, false)
	if err != nil {
		return err
	}
	return decode(machineName, "agents", data, out)
}
