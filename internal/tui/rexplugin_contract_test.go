package tui

// Contract tests of rex/recado.lua: its two actions run by the installed rex, on
// a private server, with a stand-in recado for their answers. No Rex app is
// connected, so the test stands for the person at the picker.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/testenv"
)

const standInRecado = `#!/bin/sh
d='%s'
case "$*" in
"machine ls --json") f=machines ;;
"agents --json") f=local.live ;;
"agents --json --all") f=local ;;
"agents --machine "*" --json") f=$3.live ;;
"agents --machine "*" --json --all") f=$3 ;;
"focus "*)
	printf '%%s|%%s|%%s\n' "$2" "${REX_CLIENT-unset}" "${REX_BLOCK-unset}" >>"$d/focused"
	[ ! -f "$d/focus.fail" ] || { cat "$d/focus.fail" >&2; exit 1; }
	exit 0 ;;
tui)
	echo "stand-in tui"
	read -r _
	exit 0 ;;
esac
if [ -f "$d/${f%%.live}.slow" ]; then
	echo $$ >>"$d/slow.pids"
	exec sleep 30
fi
f=${f%%.live}
[ ! -f "$d/$f.fail" ] || { cat "$d/$f.fail" >&2; exit 1; }
[ "$f" = machines ] || case " $* " in *" --all "*) ;; *) f=$f.live ;; esac
cat "$d/$f.json"
`

type plugin struct {
	t    *testing.T
	path string // rex/recado.lua
	dir  string // the stand-in recado and its answers
	// asAction runs the picker as an action of init.lua, as Rex runs it from a
	// key, instead of as a script.
	asAction bool
}

func newPlugin(t *testing.T) plugin {
	t.Helper()
	testenv.RexServer(t)
	// HOME is the private one; without this file zsh stops to set itself up.
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".zshrc"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.Abs("../../rex/recado.lua")
	if err != nil {
		t.Fatal(err)
	}
	p := plugin{t: t, path: path, dir: t.TempDir()}
	p.write("recado", fmt.Sprintf(standInRecado, p.dir))
	if err := os.Chmod(filepath.Join(p.dir, "recado"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", p.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	p.answers(map[string][]agents.Agent{"local": {}})
	return p
}

func (p plugin) write(name, body string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(body), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p plugin) read(name string) string {
	p.t.Helper()
	body, err := os.ReadFile(filepath.Join(p.dir, name))
	if err != nil {
		p.t.Fatal(err)
	}
	return string(body)
}

// answers sets what the stand-in lists: every Machine but local is configured.
func (p plugin) answers(listings map[string][]agents.Agent) {
	p.t.Helper()
	var machines []map[string]string
	for name, list := range listings {
		if name != "local" {
			machines = append(machines, map[string]string{"name": name})
		}
		live := slices.DeleteFunc(slices.Clone(list), func(a agents.Agent) bool { return !a.Live })
		for file, list := range map[string][]agents.Agent{name + ".json": list, name + ".live.json": live} {
			body, err := json.Marshal(map[string]any{"agents": list})
			if err != nil {
				p.t.Fatal(err)
			}
			p.write(file, string(body))
		}
	}
	slices.SortFunc(machines, func(a, b map[string]string) int { return strings.Compare(a["name"], b["name"]) })
	body, err := json.Marshal(map[string]any{"machines": machines})
	if err != nil {
		p.t.Fatal(err)
	}
	p.write("machines.json", string(body))
}

type pickItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Detail   string `json:"detail"`
}

type picked struct {
	OK    bool       `json:"ok"`
	Err   string     `json:"err"`
	Items []pickItem `json:"items"`
}

// pick runs the recado_agents action and chooses the item with the id choose,
// none when empty. prelude is Lua run first, and ctx the action's context.
func (p plugin) pick(choose, ctx, prelude string) picked {
	p.t.Helper()
	chosen := "nil, 'cancelled'"
	if choose != "" {
		chosen = strconv.Quote(choose)
	}
	if ctx == "" {
		ctx = "{ client_id = 'client-1' }"
	}
	script := fmt.Sprintf(`
local actions = {}
rex.action = function(a) actions[a.name] = a end
local recado = dofile(%q)
local shown
rex.ui.pick = function(o) shown = o; return %s end
%s
local ok, err = pcall(actions.recado_agents.run, %s, {})
return { ok = ok, err = err and tostring(err) or "", items = shown and shown.items }
`, p.path, chosen, prelude, ctx)
	cmd := exec.Command("rex", "--autostart=false", "do", "-", "--json")
	cmd.Stdin = strings.NewReader(script)
	if p.asAction {
		config := filepath.Join(os.Getenv("REX_RUNTIME_DIR"), "init.lua")
		body := "rex.action{ name = 'probe', title = 'Probe', run = function()\n" + script + "end }\n"
		if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
			p.t.Fatal(err)
		}
		if out, err := exec.Command("rex", "--autostart=false", "config", "reload").CombinedOutput(); err != nil {
			p.t.Fatalf("rex config reload: %v\n%s", err, out)
		}
		cmd = exec.Command("rex", "--autostart=false", "do", "probe", "--json")
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		p.t.Fatalf("rex do: %v\n%s", err, stderr.String())
	}
	if stderr.Len() > 0 {
		p.t.Log(stderr.String())
	}
	var got picked
	if err := json.Unmarshal(out, &got); err != nil {
		p.t.Fatalf("rex do: want JSON, got %q: %v", out, err)
	}
	return got
}

func inRex(id, state, launchedBy string) agents.Agent {
	return agents.Agent{
		ID: id, Address: "recado://local/" + id, Name: id, Live: true, State: state,
		LaunchedBy: launchedBy, RexBlock: "block:" + id,
	}
}

func ids(items []pickItem) []string {
	var out []string
	for _, i := range items {
		out = append(out, i.ID)
	}
	return out
}

func TestContractRexPluginWaitsAsTheTUIDoes(t *testing.T) {
	p := newPlugin(t)
	const self = "11111111-2222-3333-4444-555555555555"
	gone := inRex("gone", "", "recado://local/over-gone")
	gone.Live = false
	unknown := inRex("unknown", "unknown", "")
	unknown.Live = false
	listings := map[string][]agents.Agent{
		"local": {
			inRex("asking", "asking", ""),
			inRex("alone", "idle", ""),
			inRex("over-asking", "idle", ""),
			inRex("asking-sub", "asking", "recado://local/over-asking"),
			inRex("over-busy", "idle", ""),
			inRex("busy-sub", "busy", "recado://local/over-busy"),
			inRex("over-remote", "idle", ""),
			inRex("over-two", "idle", ""),
			inRex("middle", "idle", "recado://local/over-two"),
			inRex("leaf", "busy", "recado://local/middle"),
			inRex("over-gone", "idle", ""),
			gone,
			inRex("below-gone", "busy", "recado://local/gone"),
			inRex("orphan", "idle", "recado://local/nobody"),
			inRex("of-remote", "busy", "recado://pi/pi-over-local"),
			inRex("silent", "", ""),
			unknown,
			inRex("ring-a", "busy", "recado://local/ring-b"),
			inRex("ring-b", "busy", "recado://local/ring-a"),
			inRex("over-done", "idle", ""),
			inRex("done-sub", "idle", "recado://local/over-done"),
		},
		"pi": {
			inRex("far-sub", "busy", "recado+upstream://"+self+"/over-remote"),
			inRex("pi-over-local", "idle", ""),
			inRex("pi-over-busy", "idle", ""),
			inRex("pi-busy-sub", "busy", "recado://local/pi-over-busy"),
			// A creator on a third Machine is not this one's agent of that id.
			inRex("elsewhere", "busy", "recado://nas/alone"),
		},
	}
	p.answers(listings)
	want := []string{"local/alone", "local/asking", "local/asking-sub", "local/over-done"}

	var groups []Group
	for _, name := range []string{"local", "pi"} {
		list := slices.Clone(listings[name])
		for i := range list {
			list[i].Address = "recado://" + name + "/" + list[i].ID
			if name != "local" {
				list[i].LaunchedBy = creatorFromHere(list[i].LaunchedBy, name, self)
			}
		}
		groups = append(groups, Group{Machine: name, Agents: list})
	}
	var tui []string
	for _, r := range BuildRows(groups, time.Now(), "") {
		if r.Waiting {
			tui = append(tui, strings.TrimPrefix(r.Address, "recado://"))
		}
	}
	slices.Sort(tui)

	got := p.pick("", "", "")
	var lua []string
	for _, i := range got.Items {
		if strings.HasPrefix(i.Subtitle, "WAITING") {
			lua = append(lua, i.ID)
		}
	}
	slices.Sort(lua)
	if !slices.Equal(tui, want) || !slices.Equal(lua, want) {
		t.Fatalf("waiting:\nTUI    %v\nplugin %v\nwant   %v\nerr %q", tui, lua, want, got.Err)
	}
}

func TestContractRexPluginPickerListsAgents(t *testing.T) {
	p := newPlugin(t)
	odd := inRex("odd", "busy", "")
	odd.Name = "a \"b\" 'c' $(d) %s\n\x1b[31me\tñ 日"
	unnamed := inRex("unnamed", "busy", "")
	unnamed.Name, unnamed.CWD = "", "/srv/my project"
	outside := inRex("outside", "idle", "")
	outside.RexBlock = ""
	gone := inRex("gone", "", "")
	gone.Live = false
	p.answers(map[string][]agents.Agent{
		"local": {odd, outside, gone, inRex("zed", "idle", "")},
		"beta":  {unnamed, inRex("wait-b", "asking", "")},
		"alpha": {inRex("busy-a", "busy", ""), inRex("wait-a", "idle", "")},
	})

	got := p.pick("", "", "")

	want := []string{"local/zed", "alpha/wait-a", "beta/wait-b", "local/odd", "alpha/busy-a", "beta/unnamed"}
	if !got.OK || !slices.Equal(ids(got.Items), want) {
		t.Fatalf("items = %v (err %q), want %v", ids(got.Items), got.Err, want)
	}
	if i := got.Items[3]; i.Title != `a "b" 'c' $(d) %s e ñ 日` || i.Detail != "local" || i.Subtitle != "busy" {
		t.Errorf("odd name: %+v", i)
	}
	if i := got.Items[5]; i.Title != "my project" || i.Detail != "beta" || i.Subtitle != "busy · /srv/my project" {
		t.Errorf("unnamed agent: %+v", i)
	}
}

func TestContractRexPluginPickerLeavesOutSlowAndFailingMachines(t *testing.T) {
	p := newPlugin(t)
	p.answers(map[string][]agents.Agent{
		"local": {inRex("here", "busy", "")},
		"slow1": {}, "slow2": {}, "broken": {},
	})
	p.write("slow1.slow", "")
	p.write("slow2.slow", "")
	p.write("broken.fail", "Error: ssh: no route to host\n")

	start := time.Now()
	got := p.pick("", "", "")
	took := time.Since(start)

	want := []string{"local/here", "skipped broken", "skipped slow1", "skipped slow2"}
	if !got.OK || !slices.Equal(ids(got.Items), want) {
		t.Fatalf("items = %v (err %q), want %v", ids(got.Items), got.Err, want)
	}
	for i, problem := range []string{"ssh: no route to host", "no answer in 3 s", "no answer in 3 s"} {
		if got.Items[i+1].Subtitle != problem {
			t.Errorf("%s: %q, want %q", got.Items[i+1].ID, got.Items[i+1].Subtitle, problem)
		}
	}
	// One after the other, the two slow machines alone would take 6 s.
	if took < 3*time.Second || took >= 6*time.Second {
		t.Errorf("took %s, want the machines read side by side, 3 s each", took)
	}
	for _, field := range strings.Fields(p.read("slow.pids")) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		testenv.Eventually(t, "the slow read "+field+" to be stopped", func() (bool, string) {
			err := syscall.Kill(pid, 0)
			return err != nil, "still running"
		})
	}
}

func TestContractRexPluginPickerSaysWhatIsMissing(t *testing.T) {
	p := newPlugin(t)

	got := p.pick("", "", `recado.bin = "/nonexistent/recado"`)
	if got.OK || !strings.HasPrefix(got.Err, "recado: recado not found") || got.Items != nil {
		t.Errorf("no recado: %+v", got)
	}

	got = p.pick("", "", "")
	if !got.OK || !slices.Equal(ids(got.Items), []string{"none"}) || got.Items[0].Title != "No live agents with a Rex block" {
		t.Errorf("no agents: %+v", got)
	}
}

func TestContractRexPluginJumpsToALocalAgent(t *testing.T) {
	p := newPlugin(t)
	p.answers(map[string][]agents.Agent{"local": {inRex("here", "busy", "")}})
	t.Setenv("REX_BLOCK", "block:of-the-caller")

	if got := p.pick("local/here", "", ""); !got.OK {
		t.Fatalf("jump: %s", got.Err)
	}
	if got := p.read("focused"); got != "here|client-1|unset\n" {
		t.Errorf("recado focus got %q, want the agent, the app and no block", got)
	}

	p.write("focus.fail", "Error: no Rex app is connected\n")
	if got := p.pick("local/here", "", ""); got.Err != "recado: no Rex app is connected" {
		t.Errorf("failed focus: %q", got.Err)
	}
}

// The host and its app are stand-ins: the host's calls go to the private server,
// save those about apps.
func TestContractRexPluginJumpsToAnotherMachine(t *testing.T) {
	p := newPlugin(t)
	session, window, block := testenv.RexWindow(t, "far", "sleep 30")
	far := inRex("far", "busy", "")
	far.RexBlock = block
	far.RexSession = "session:01900000-0000-7000-8000-000000000000" // it moved since
	p.answers(map[string][]agents.Agent{"local": {}, "pi": {far}})
	host := func(apps string) string {
		return fmt.Sprintf(`
local call = rex.call
rex.servers = function() return { "pi" } end
rex.server = function(label)
	return { call = function(method, args)
		if method == "client.list" then return { clients = %s } end
		if method == "client.perform" then
			local log = assert(io.open(%q, "a"))
			log:write(args.client_id, " ", args.action, " ", args.args.session_id, " ", args.args.window_id, "\n")
			log:close()
			return {}
		end
		return call(method, args)
	end }
end
`, apps, filepath.Join(p.dir, "performed"))
	}

	if got := p.pick("pi/far", "", ""); got.Err != "recado: add a Rex host named pi to jump to its agents" {
		t.Errorf("no host: %q", got.Err)
	}
	got := p.pick("pi/far", "", host(`{ { client_id = "c", info = { kind = "cli" } } }`))
	if got.Err != "recado: connect the Rex app to the host pi" {
		t.Errorf("no app: %q", got.Err)
	}

	two := `{ { client_id = "app-other", info = { kind = "app", label = "other" } },
		{ client_id = "app-mine", info = { kind = "app", label = "mine" } } }`
	// The app that ran the action is "mine" on this server too.
	mine := host(two) + `
local passed = rex.call
rex.call = function(method, args)
	if method == "client.list" then
		return { clients = { { client_id = "client-1", info = { kind = "app", label = "mine" } } } }
	end
	return passed(method, args)
end
`
	// The server's PATH lacks the stand-in.
	p.asAction = true
	mine += fmt.Sprintf("recado.bin = %q\n", filepath.Join(p.dir, "recado"))
	if got := p.pick("pi/far", "", mine); !got.OK {
		t.Fatalf("jump: %s\n%s", got.Err, p.read("performed"))
	}
	if got, want := p.read("performed"), "app-mine session.select "+session+" "+window+"\n"; got != want {
		t.Errorf("the app was asked %q, want %q", got, want)
	}
	out, err := exec.Command("rex", "--autostart=false", "session", "inspect", session, "--json").Output()
	if err != nil || !strings.Contains(string(out), block) {
		t.Fatalf("session inspect: %v\n%s", err, out)
	}
	var view struct {
		Active  string `json:"active_window_id"`
		Windows []struct {
			ID      string `json:"window_id"`
			Focused string `json:"focused_block_id"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(out, &view); err != nil {
		t.Fatal(err)
	}
	focused := ""
	for _, w := range view.Windows {
		if w.ID == view.Active {
			focused = w.Focused
		}
	}
	if view.Active != window || focused != block {
		t.Errorf("active window %s and its block %s, want the agent's %s %s", view.Active, focused, window, block)
	}
}

// The action runs with the plugin beside init.lua, loaded and bound as README
// shows.
func TestContractRexPluginOpensTheTUI(t *testing.T) {
	p := newPlugin(t)
	config := filepath.Join(os.Getenv("REX_RUNTIME_DIR"), "init.lua")
	source, err := os.ReadFile(p.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(config), "recado.lua"), source, 0o600); err != nil {
		t.Fatal(err)
	}
	load := func(bin string) {
		t.Helper()
		body := fmt.Sprintf(`local recado = require("recado")
recado.bin = %q
rex.bind("ctrl+alt+r", "recado_tui")
rex.bind("ctrl+alt+g", "recado_agents")
`, bin)
		if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"config", "check"}, {"config", "reload"}} {
			cmd := exec.Command("rex", append([]string{"--autostart=false"}, args...)...)
			cmd.Env = append(os.Environ(), "REX_CONFIG="+config)
			if out, err := cmd.CombinedOutput(); err != nil || strings.Contains(strings.ToLower(string(out)), "warn") {
				t.Fatalf("rex %v: %v\n%s", args, err, out)
			}
		}
	}
	session, _, block := testenv.RexWindow(t, "work", "sleep 30")
	rex := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("rex", append([]string{"--autostart=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("rex %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	// open runs the action and returns the floating block it added, once that
	// shows text.
	open := func(text string) string {
		t.Helper()
		before := rex("session", "inspect", session, "--json")
		rex("do", "recado_tui", "-b", block)
		var view struct {
			Windows []struct {
				Focused string `json:"focused_block_id"`
				Layers  []struct {
					ID string `json:"layer_id"`
				} `json:"floating_layers"`
			} `json:"windows"`
			Active string `json:"active_window_id"`
		}
		after := rex("session", "inspect", session, "--json")
		if err := json.Unmarshal([]byte(after), &view); err != nil {
			t.Fatal(err)
		}
		floating := ""
		for _, w := range view.Windows {
			if w.Focused != "" && w.Focused != block && !strings.Contains(before, w.Focused) {
				floating = w.Focused
			}
		}
		if floating == "" {
			t.Fatalf("no new focused block after recado_tui:\n%s", after)
		}
		testenv.Eventually(t, "the floating terminal to show "+text, func() (bool, string) {
			screen := rex("capture", "-b", floating)
			return strings.Contains(screen, text), screen
		})
		return floating
	}
	closes := func(floating string) {
		t.Helper()
		rex("send-key", "-b", floating, "enter")
		testenv.Eventually(t, "the floating layer to close", func() (bool, string) {
			view := rex("session", "inspect", session, "--json")
			return !strings.Contains(view, floating), view
		})
	}

	load(filepath.Join(p.dir, "recado"))
	closes(open("stand-in tui"))

	// The picker too is there: with no app connected it has nobody to ask.
	load(filepath.Join(p.dir, "recado"))
	out, err := exec.Command("rex", "--autostart=false", "do", "recado_agents").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "recado: no picker: no_client") {
		t.Errorf("rex do recado_agents: %v: %s", err, out)
	}

	load("/nonexistent/recado")
	closes(open("recado not found"))
}

// The hosts and apps are stand-ins, as above. The server the action ran on is
// the one rex.call reaches, also when it is a third host (ctx.server).
func TestContractRexPluginMovesOnlyTheCallersApp(t *testing.T) {
	p := newPlugin(t)
	session, window, block := testenv.RexWindow(t, "far", "sleep 30")
	far := inRex("far", "busy", "")
	far.RexBlock, far.RexSession = block, session
	p.answers(map[string][]agents.Agent{"local": {}, "pi": {far}})

	app := func(id, label string) string {
		if label == "" {
			return fmt.Sprintf(`{ client_id = %q, info = { kind = "app" } }`, id)
		}
		return fmt.Sprintf(`{ client_id = %q, info = { kind = "app", label = %q } }`, id, label)
	}
	// here lists the apps of the server the action ran on, and there those of
	// the host pi.
	stubs := func(here, there []string) string {
		return fmt.Sprintf(`
local call = rex.call
local function stand(apps)
	return function(method, args)
		if method == "client.list" then return { clients = apps } end
		if method == "client.perform" then
			local log = assert(io.open(%q, "a"))
			log:write(args.client_id, "\n")
			log:close()
			return {}
		end
		return call(method, args)
	end
end
rex.servers = function() return { "pi" } end
rex.server = function() return { call = stand({ %s }) } end
rex.call = stand({ %s })
`, filepath.Join(p.dir, "performed"), strings.Join(there, ", "), strings.Join(here, ", "))
	}

	const (
		onItsServer = `{ client_id = "client-1" }`
		onThirdHost = `{ client_id = "client-1", server = "nas" }`
		onPi        = `{ client_id = "client-1", server = "pi" }`
		connect     = "recado: connect the Rex app to the host pi"
		several     = "recado: several Rex apps are connected to the host pi; cannot tell which is yours"
	)
	mine := []string{app("client-1", "mine")}
	for _, c := range []struct {
		name        string
		ctx         string
		here, there []string
		err, moved  string
	}{
		{"only another's app", onItsServer, mine, []string{app("app-other", "other")}, connect, ""},
		{"only another's app, third host", onThirdHost, mine, []string{app("app-other", "other")}, connect, ""},
		{"own app, third host", onThirdHost, mine, []string{app("app-other", "other"), app("app-mine", "mine")}, "", "app-mine\n"},
		{"caller without a label", onItsServer, []string{app("client-1", "")}, []string{app("app-other", "")}, connect, ""},
		{"caller not listed", onThirdHost, nil, []string{app("app-other", "other")}, connect, ""},
		{"two with the label", onItsServer, mine, []string{app("app-a", "mine"), app("app-b", "mine")}, several, ""},
		// On pi itself, rex.call reaches pi and the caller's ID is good there.
		{"the very client", onPi, []string{app("app-other", "mine"), app("client-1", "mine")}, nil, "", "client-1\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p.t = t
			p.write("performed", "")
			got := p.pick("pi/far", c.ctx, stubs(c.here, c.there))
			if got.Err != c.err {
				t.Errorf("err %q, want %q", got.Err, c.err)
			}
			if moved := p.read("performed"); moved != c.moved {
				t.Errorf("moved %q, want %q (window %s)", moved, c.moved, window)
			}
		})
	}
}

func TestContractRexPluginLeavesOutMalformedAgents(t *testing.T) {
	p := newPlugin(t)
	const good = `"id":"good","live":true,"rex_block":"b"`
	entries := []string{
		`{` + good + `}`,
		`{"name":"no id","live":true,"rex_block":"b"}`,
		`{"id":"","live":true,"rex_block":"b"}`,
		`{"id":7,"live":true,"rex_block":"b"}`,
		`7`, `"agent"`, `null`,
	}
	for _, field := range []string{
		`"name":7`, `"cwd":["a"]`, `"state":true`, `"launched_by":7`,
		`"live":"yes"`, `"rex_block":7`, `"rex_session":{}`,
	} {
		key, _, _ := strings.Cut(field, ":")
		id := "bad-" + strings.Trim(key, `"`)
		// The later key wins over the well-typed one before it.
		entries = append(entries, fmt.Sprintf(`{"id":%q,"live":true,"rex_block":"b",%s}`, id, field))
	}
	entries = append(entries, `{"id":"last","live":true,"rex_block":"b","cwd":null}`)
	p.write("local.json", `{"agents":[`+strings.Join(entries, ",")+`]}`)

	got := p.pick("", "", "")

	if want := []string{"local/good", "local/last"}; !got.OK || !slices.Equal(ids(got.Items), want) {
		t.Fatalf("items = %v (err %q), want %v", ids(got.Items), got.Err, want)
	}
}
