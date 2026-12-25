package launch_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Only the command line may reach the Launcher. If anything that handles a
// message could import it, a messaging bug could start a session.
func TestOnlyTheCommandLineImportsLaunch(t *testing.T) {
	const (
		module = "github.com/vieitesss/recado/"
		launch = module + "internal/launch"
	)
	inLaunch := func(pkg string) bool { return pkg == launch || strings.HasPrefix(pkg, launch+"/") }
	out, err := exec.Command("go", "list", "-f", `{{.ImportPath}} {{join .Deps " "}}`, module+"...").Output()
	if err != nil {
		t.Fatal(err)
	}
	checked := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pkg, deps, _ := strings.Cut(line, " ")
		if pkg == module+"cmd/recado" || inLaunch(pkg) {
			continue
		}
		checked[pkg] = true
		for _, dep := range strings.Fields(deps) {
			if inLaunch(dep) {
				t.Errorf("%s depends on %s", pkg, dep)
			}
		}
	}
	for _, pkg := range []string{"deliver", "relay", "remote", "store", "machine", "tui"} {
		if !checked[module+"internal/"+pkg] {
			t.Errorf("internal/%s was not checked", pkg)
		}
	}
}
