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
	"os/exec"
	"strconv"
	"strings"
	"syscall"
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
	// Stderr, when set, receives the remote command's stderr after it succeeds.
	// A failed command reports its stderr in the error instead.
	Stderr io.Writer
	// IdentifyTimeout bounds asking another recado for its identity; zero uses
	// IdentifyTimeout.
	IdentifyTimeout time.Duration
	// UnpinTimeout bounds asking another recado to unpin; zero uses
	// UnpinTimeout.
	UnpinTimeout time.Duration
	// CheckTimeout bounds asking another recado to check this machine; zero uses
	// CheckTimeout.
	CheckTimeout time.Duration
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

func run(machineName string, cmd *exec.Cmd, stdin []byte, attachments bool, forward io.Writer) ([]byte, error) {
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil
	}
	if err != nil {
		return nil, failure(machineName, err, stderr.String(), attachments)
	}
	if forward != nil {
		_, _ = forward.Write(stderr.Bytes())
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
	State  string `json:"state,omitempty"`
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
	out, err := run(machineName, cmd, line, hasAttachments, c.Stderr)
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

// oldFlagWatcher passes stderr through and notes whether a whole line is the
// old-flag rejection, keeping at most 64 bytes of it.
type oldFlagWatcher struct {
	out   io.Writer
	line  [64]byte
	n     int
	found bool
}

func (w *oldFlagWatcher) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			w.note()
		} else if w.n < len(w.line) {
			w.line[w.n] = b
			w.n++
		}
	}
	return w.out.Write(p)
}

func (w *oldFlagWatcher) note() {
	s := string(bytes.TrimSuffix(w.line[:w.n], []byte("\r")))
	if s == "unknown flag: --attachments" || s == "recado: unknown flag: --attachments" {
		w.found = true
	}
	w.n = 0
}

func (w *oldFlagWatcher) oldFlag(err error) bool {
	w.note()
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 2 && w.found
}

// OutboxStream streams recado outbox --follow from machine for the Upstream
// names this machine goes by. The last name wins on a remote recado that reads
// only one --host, so callers put the installation id last. When an older recado
// rejects --attachments, it retries once without the flag.
func (c Client) OutboxStream(ctx context.Context, machineName string, names []string, after int64, stderr io.Writer) (*Stream, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	ctx, cancel := context.WithCancel(ctx)
	start := func(withAttachments bool, stderr io.Writer) (*exec.Cmd, io.ReadCloser, error) {
		args := []string{"outbox", "--follow"}
		if withAttachments {
			args = append(args, "--attachments")
		}
		for _, name := range names {
			args = append(args, "--host", name)
		}
		cmd, err := c.commandContext(ctx, machineName, append(args, "--after", strconv.FormatInt(after, 10), "--json")...)
		if err != nil {
			return nil, nil, err
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return cmd.Process.Kill()
			}
			return nil
		}
		cmd.Stderr, cmd.WaitDelay = stderr, streamWaitDelay
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			_ = out.Close()
			return nil, nil, err
		}
		return cmd, out, nil
	}
	watch := &oldFlagWatcher{out: stderr}
	cmd, stdout, err := start(true, watch)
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
		n, copyErr := io.Copy(pw, stdout)
		waitErr := cmd.Wait()
		if n == 0 && ctx.Err() == nil && watch.oldFlag(waitErr) {
			next, nextOut, err := start(false, stderr)
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_, copyErr = io.Copy(pw, nextOut)
			_ = next.Wait()
		}
		if copyErr != nil {
			_ = pw.CloseWithError(copyErr)
		}
	}()
	return &Stream{Stdout: pr, close: func() { cancel(); _ = pw.Close(); <-done }}, nil
}

// Agents runs `recado agents --json` on machine, with --all when withGone, and
// decodes what it prints into out. The caller checks the values out then holds.
func (c Client) Agents(ctx context.Context, machineName string, withGone bool, out any) error {
	args := []string{"agents", "--json"}
	if withGone {
		args = append(args, "--all")
	}
	cmd, err := c.commandContext(ctx, machineName, args...)
	if err != nil {
		return err
	}
	cmd.WaitDelay = 200 * time.Millisecond
	data, err := run(machineName, cmd, nil, false, c.Stderr)
	if err != nil {
		return err
	}
	return decode(machineName, "agents", data, out)
}
