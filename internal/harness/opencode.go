package harness

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vieitesss/recado/internal/skill"
	"github.com/vieitesss/recado/internal/store"
)

const opencodeTimeout = 2 * time.Second

// OpenCode is the OpenCode adapter: a plugin inside the OpenCode server
// listens on a unix socket and turns each frame into a queued prompt.
type OpenCode struct {
	// Home is where the user's .config lives; empty means the real home.
	Home string
}

func (o *OpenCode) Name() string { return "opencode" }

// QueuesWhileBusy reports OpenCode's promise: a prompt admitted with delivery
// "queue" mid-turn becomes its own turn once the running one ends.
func (o *OpenCode) QueuesWhileBusy() bool { return true }

// SingleSession reports that OpenCode's shared server runs several sessions at
// once, so a session start retires none of the ids it registered.
func (o *OpenCode) SingleSession() bool { return false }

// Push writes one JSON frame to the socket the OpenCode plugin listens on. The
// frame names the agent because one plugin process serves every session it
// knows; the text is rendered by the delivery layer. The push waits for the
// plugin's acknowledgement, which it writes only after the session admitted the
// queued prompt, so a frame for a session the plugin cannot reach comes back as
// an error and the message stays stored for a later drain. The frame carries the
// message id, by which the plugin knows a repeat.
func (o *OpenCode) Push(agent store.Agent, msg Outgoing) error {
	if agent.Endpoint == "" {
		return fmt.Errorf("opencode: the registry entry has no socket endpoint")
	}
	conn, err := net.DialTimeout("unix", agent.Endpoint, opencodeTimeout)
	if err != nil {
		return fmt.Errorf("opencode: dial %s: %w", agent.Endpoint, err)
	}
	defer conn.Close()
	if err := conn.SetWriteDeadline(time.Now().Add(opencodeTimeout)); err != nil {
		return err
	}
	line, err := json.Marshal(prompt{ID: msg.Envelope.ID, Agent: agent.ID, Text: msg.Text})
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("opencode: write %s: %w", agent.Endpoint, err)
	}
	return awaitAck(conn, opencodeTimeout, "opencode")
}

// Shims is the plugin `recado skill setup` installs for OpenCode.
func (o *OpenCode) Shims() []Shim {
	f, err := o.shim()
	if err != nil {
		return nil
	}
	return []Shim{{Path: f.Path, Content: f.Content, Mode: f.Mode}}
}

func (o *OpenCode) shim() (skill.File, error) {
	dir, err := o.configDir()
	if err != nil {
		return skill.File{}, err
	}
	return skill.File{
		Path:    filepath.Join(dir, "plugins", "recado.js"),
		Content: Plugin(),
		Mode:    0o644,
		Marker:  skill.MarkerShim,
	}, nil
}

func (o *OpenCode) configDir() (string, error) {
	if o.Home == "" {
		if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
			return filepath.Join(dir, "opencode"), nil
		}
	}
	home := o.Home
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	return filepath.Join(home, ".config", "opencode"), nil
}

//go:embed opencode-plugin.js
var opencodePlugin string

const openCodeShimVersion = "7"

// Plugin is the file `recado skill setup` installs into OpenCode, version-stamped
// on its first line.
func Plugin() []byte {
	return []byte(`// recado-shim: "` + openCodeShimVersion + `"` + "\n" + opencodePlugin)
}

// minOpenCodeVersion is the first OpenCode release with the v2 plugin API and
// the session.prompt delivery mode recado needs.
const minOpenCodeVersion = "2.0.0"

// Check reports whether this machine can receive messages in OpenCode: the
// binary is new enough, and the installed plugin is the current one.
func (o *OpenCode) Check() error {
	path, err := exec.LookPath("opencode")
	if err != nil {
		return fmt.Errorf("opencode is not on PATH: %w", err)
	}
	out, err := exec.Command(path, "--version").Output()
	if err != nil {
		return fmt.Errorf("opencode --version: %w", err)
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return fmt.Errorf("opencode --version printed nothing")
	}
	version := fields[len(fields)-1]
	if !versionAtLeast(version, minOpenCodeVersion) {
		return fmt.Errorf("opencode %s is older than %s", strings.TrimPrefix(version, "v"), minOpenCodeVersion)
	}
	shim, err := o.shim()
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

// FailOpen reports that OpenCode's plugin treats any hook failure the same
// way; it has no blocking exit code to avoid.
func (o *OpenCode) FailOpen() bool { return false }

// readHookInput reads the hook payload without waiting forever on a caller
// that leaves the pipe open, as an older plugin that did not close its child's
// stdin does.
func readHookInput(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	if d, ok := r.(interface{ SetReadDeadline(time.Time) error }); ok {
		if err := d.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err == nil {
			defer func() { _ = d.SetReadDeadline(time.Time{}) }()
		}
	}
	input, err := io.ReadAll(r)
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, err
	}
	return input, nil
}

// PrepareHook owns OpenCode's hook payload: the session's own directory and
// a move that continues the same session.
func (o *OpenCode) PrepareHook(req HookRequest) (HookPlan, error) {
	plan := DefaultHook(req)
	input, err := readHookInput(req.Input)
	if err != nil {
		return HookPlan{}, err
	}
	var in struct {
		Directory string `json:"directory"`
		Source    string `json:"source"`
	}
	_ = json.Unmarshal(input, &in)
	directory := strings.TrimSpace(in.Directory)
	if filepath.IsAbs(directory) {
		directory = filepath.Clean(directory)
	}
	plan.Configure = func(agent *store.Agent) error {
		if directory == "" || !filepath.IsAbs(directory) {
			return nil
		}
		info, err := os.Stat(directory)
		if err != nil || !info.IsDir() {
			return nil
		}
		agent.CWD = directory
		agent.Name = store.DeriveName(directory)
		return nil
	}
	if req.Event == "session-start" && in.Source == "move" {
		plan.KeepSession = true
	}
	return plan, nil
}

type prompt struct {
	ID    string `json:"id,omitempty"`
	Agent string `json:"agent"`
	Text  string `json:"text"`
}
