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
	return exec.Command(prefix[0], argv...), nil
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
var oldFlagRejection = []string{
	"unknown flag: --attachments",
	"recado: unknown flag: --attachments",
}

// stderrGuard holds back stderr that could be the old flag rejection until the
// process either proves it is that rejection or prints anything else.
type stderrGuard struct {
	target io.Writer
	hold   bool
	mu     sync.Mutex
	buf    []byte
	done   bool
}

func (g *stderrGuard) Write(p []byte) (int, error) {
	if !g.hold {
		return g.target.Write(p)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		_, err := g.target.Write(p)
		return len(p), err
	}
	g.buf = append(g.buf, p...)
	if couldBeOldFlagRejection(g.buf) {
		return len(p), nil
	}
	_, err := g.target.Write(g.buf)
	g.buf = nil
	g.done = true
	return len(p), err
}

func couldBeOldFlagRejection(buf []byte) bool {
	trimmed := bytes.TrimRight(buf, "\r\n")
	for _, want := range oldFlagRejection {
		if bytes.HasPrefix([]byte(want), trimmed) {
			return true
		}
	}
	return false
}

func (g *stderrGuard) commit() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return
	}
	g.done = true
	if len(g.buf) > 0 {
		_, _ = g.target.Write(g.buf)
		g.buf = nil
	}
}

func (g *stderrGuard) isOldFlagRejection(waitErr error) bool {
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ExitCode() != 2 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return false
	}
	msg := string(bytes.TrimRight(g.buf, "\r\n"))
	for _, want := range oldFlagRejection {
		if msg == want {
			g.done = true
			g.buf = nil
			return true
		}
	}
	return false
}

// streamProcess is one launched outbox command and its stderr.
type streamProcess struct {
	cmd             *exec.Cmd
	stdout          *os.File
	stderr          *stderrGuard
	withAttachments bool
	done            chan struct{}
	waitErr         error
}

func (p *streamProcess) kill() {
	select {
	case <-p.done:
		return
	default:
		_ = p.cmd.Process.Kill()
	}
}

// processStream streams a remote outbox; when an older recado rejects
// --attachments, it retries once without the flag within the same pull.
type processStream struct {
	ctx     context.Context
	client  Client
	machine string
	names   []string
	after   int64
	stderr  io.Writer
	mu      sync.Mutex
	proc    *streamProcess
	closed  bool
	stop    func() bool
}

func (p *processStream) start(withAttachments bool) (*streamProcess, error) {
	args := []string{"outbox", "--follow"}
	if withAttachments {
		args = append(args, "--attachments")
	}
	for _, name := range p.names {
		args = append(args, "--host", name)
	}
	cmd, err := p.client.command(p.machine, append(args, "--after", strconv.FormatInt(p.after, 10), "--json")...)
	if err != nil {
		return nil, err
	}
	stdout, writeEnd, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	guard := &stderrGuard{target: p.stderr, hold: withAttachments}
	cmd.Stdout = writeEnd
	cmd.Stderr = guard
	cmd.WaitDelay = streamWaitDelay
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = writeEnd.Close()
		return nil, err
	}
	_ = writeEnd.Close()
	proc := &streamProcess{
		cmd: cmd, stdout: stdout, stderr: guard,
		withAttachments: withAttachments, done: make(chan struct{}),
	}
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.done)
	}()
	return proc, nil
}

func (p *processStream) killCurrent() {
	p.mu.Lock()
	proc := p.proc
	p.mu.Unlock()
	if proc != nil {
		proc.kill()
	}
}

// Read reads stdout, transparently falling back once to an outbox command
// without --attachments when the remote recado rejects only that flag.
func (p *processStream) Read(b []byte) (int, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return 0, io.ErrClosedPipe
		}
		proc := p.proc
		p.mu.Unlock()
		if proc == nil {
			return 0, io.EOF
		}
		n, err := proc.stdout.Read(b)
		if n > 0 {
			proc.stderr.commit()
			return n, err
		}
		if err == nil {
			continue
		}
		if !errors.Is(err, io.EOF) {
			proc.stderr.commit()
			return 0, err
		}
		<-proc.done
		if proc.withAttachments && p.ctx.Err() == nil && proc.stderr.isOldFlagRejection(proc.waitErr) {
			_ = proc.stdout.Close()
			next, startErr := p.start(false)
			if startErr != nil {
				return 0, startErr
			}
			if p.ctx.Err() != nil {
				next.kill()
				<-next.done
				_ = next.stdout.Close()
				return 0, io.EOF
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				next.kill()
				<-next.done
				_ = next.stdout.Close()
				return 0, io.EOF
			}
			p.proc = next
			p.mu.Unlock()
			continue
		}
		proc.stderr.commit()
		_ = proc.stdout.Close()
		return 0, io.EOF
	}
}

func (p *processStream) Close() error {
	p.close()
	return nil
}

func (p *processStream) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	proc := p.proc
	stop := p.stop
	p.mu.Unlock()
	if stop != nil {
		stop()
	}
	if proc != nil {
		proc.kill()
		<-proc.done
		_ = proc.stdout.Close()
	}
}

// OutboxStream starts recado outbox --follow on machine for the Upstream
// names this machine goes by, streaming JSON frames from stdout and writing
// remote stderr to stderr. The last name wins on a remote recado that reads
// only one --host, so callers put the installation id last.
func (c Client) OutboxStream(ctx context.Context, machineName string, names []string, after int64, stderr io.Writer) (*Stream, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	p := &processStream{ctx: ctx, client: c, machine: machineName, names: names, after: after, stderr: stderr}
	proc, err := p.start(true)
	if err != nil {
		return nil, err
	}
	p.proc = proc
	p.stop = context.AfterFunc(ctx, p.killCurrent)
	return &Stream{Stdout: p, close: p.close}, nil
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
