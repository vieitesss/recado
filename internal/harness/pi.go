package harness

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

const piTimeout = 2 * time.Second

// minPiVersion is the oldest Pi recado accepts. Its extension API starts a turn
// when idle and steers a running one.
const minPiVersion = "1.2.0"

// Pi is the Pi adapter: an extension inside the Pi process listens on a unix
// socket, and turns each line it receives into a user message: a new turn when
// Pi is idle, part of the running turn when it is busy.
type Pi struct {
	// Home is where the user's .pi lives; empty means the real home directory.
	Home string
}

func (p *Pi) Name() string { return "pi" }

// QueuesWhileBusy reports that recado may push to Pi mid-turn: the extension
// sends the message as steer, so Pi holds it until the current assistant turn's
// tool calls finish and adds it to the run before the next model call.
func (p *Pi) QueuesWhileBusy() bool { return true }

// ResumesOnBackgroundExit is false: Pi is not known to start a turn when a
// background command ends.
func (p *Pi) ResumesOnBackgroundExit() bool { return false }

// SingleSession reports that Pi opens /new and /resume as a new session id in
// the same process, so the ids it registered before are gone.
func (p *Pi) SingleSession() bool { return true }

// MatchesProcess reports whether command runs a Pi process.
func (p *Pi) MatchesProcess(command string) bool { return isProcess(command, "pi") }

// FailOpen reports that Pi's extension has no blocking exit code to avoid:
// it reports any hook failure and goes on.
func (p *Pi) FailOpen() bool { return false }

// PrepareHook reads the session replacement reason and whether the installed
// shim reports messages reaching the model itself. Older shims send neither,
// keeping the turn-start and same-process start behavior they had.
func (p *Pi) PrepareHook(req HookRequest) (HookPlan, error) {
	plan := DefaultHook(req)
	plan.Process = piProcess(req.Env)
	switch req.Event {
	case "session-start":
		if reason, ok := LookupEnv(req.Env, "RECADO_PI_SESSION_REASON"); ok {
			switch reason {
			case "new", "resume", "fork":
				// These replace Pi's session runtime and discard its queues.
				plan.ReplaceQueued = true
			}
		}
	case "turn-start":
		if _, ok := LookupEnv(req.Env, "RECADO_PI_REPORTS_READ"); ok {
			plan.DeferRead = true
		}
	}
	return plan, nil
}

func piProcess(env []string) int {
	if v, ok := LookupEnv(env, "RECADO_PID"); ok {
		if pid, err := strconv.Atoi(v); err == nil && pid > 0 {
			return pid
		}
	}
	return os.Getppid()
}

// Shims is the extension `recado skill setup` installs for Pi.
func (p *Pi) Shims() ([]Shim, error) {
	f, err := p.shim()
	if err != nil {
		return nil, err
	}
	return []Shim{{Path: f.Path, Content: f.Content, Mode: f.Mode}}, nil
}

// Check reports whether this machine can receive messages in Pi: the binary is
// new enough, and the installed extension is the current one.
func (p *Pi) Check() error {
	path, err := exec.LookPath("pi")
	if err != nil {
		return fmt.Errorf("pi is not on PATH: %w", err)
	}
	out, err := exec.Command(path, "--version").Output()
	if err != nil {
		return fmt.Errorf("pi --version: %w", err)
	}
	version := strings.TrimSpace(string(out))
	if !versionAtLeast(version, minPiVersion) {
		return fmt.Errorf("pi %s is older than %s", version, minPiVersion)
	}
	shim, err := p.shim()
	if err != nil {
		return err
	}
	state, err := shim.Inspect()
	if err != nil {
		return err
	}
	if state != skill.Current {
		return fmt.Errorf("%s is %s; run recado skill setup", shim.Path, state)
	}
	return nil
}

func (p *Pi) shim() (skill.File, error) {
	home := p.Home
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return skill.File{}, err
		}
	}
	return skill.File{
		Path:    filepath.Join(home, ".pi", "agent", "extensions", "recado.ts"),
		Content: Extension(),
		Mode:    0o644,
		Marker:  skill.MarkerShim,
	}, nil
}

//go:embed pi-extension.ts
var piExtension string

const shimVersion = "13"

// Extension is the file `recado skill setup` installs into Pi, version-stamped
// on its first line.
func Extension() []byte {
	return []byte(`// recado-shim: "` + shimVersion + `"` + "\n" + piExtension)
}

// Push writes one JSON line to the socket the Pi extension listens on, with
// the text the agent should read and the message id by which the extension
// knows a repeat, and waits for the extension's answer. Pi's
// extension API does not confirm admission: an acceptance means the extension
// attempted the send, not that the session took it or answered it.
func (p *Pi) Push(agent store.Agent, msg Outgoing) error {
	if agent.Endpoint == "" {
		return errors.New("pi: the registry entry has no socket endpoint")
	}
	conn, err := net.DialTimeout("unix", agent.Endpoint, piTimeout)
	if err != nil {
		return fmt.Errorf("pi: dial %s: %w", agent.Endpoint, err)
	}
	defer conn.Close()
	if err := conn.SetWriteDeadline(time.Now().Add(piTimeout)); err != nil {
		return err
	}
	line, err := json.Marshal(pushLine{ID: msg.Envelope.ID, Text: msg.Text})
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("pi: write %s: %w", agent.Endpoint, err)
	}
	return awaitAck(conn, piTimeout, "pi")
}

type pushLine struct {
	ID   string `json:"id,omitempty"`
	Text string `json:"text"`
}
