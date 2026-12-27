package caller_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/caller"
	"github.com/vieitesss/recado/internal/harness"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func TestResolverWhoamiUsesCoreIdentity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "recado")
	st, err := store.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	const id = "76713fa4"
	if err := st.Register(store.Agent{ID: id}); err != nil {
		t.Fatalf("register agent: %v", err)
	}
	r := caller.Resolver{
		Harnesses: harness.Default(),
		Env: []string{
			"RECADO_ADDR=outer",
			"CODEX_THREAD_ID=01a22336-0000-7000-8000-969a76713fa4",
		},
		Root: root,
	}
	got, err := r.Whoami()
	if err != nil {
		t.Fatalf("Whoami: %v", err)
	}
	if got != addr.Local(id) {
		t.Fatalf("Whoami = %v, want %v", got, addr.Local(id))
	}
}

func TestResolverWhoamiDoesNotCreateStateDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing", "recado")
	r := caller.Resolver{
		Harnesses: harness.Default(),
		Env:       []string{"RECADO_ADDR=manager"},
		Root:      root,
	}
	got, err := r.Whoami()
	if err != nil || got != addr.Local("manager") {
		t.Fatalf("Whoami = %v, %v; want %v", got, err, addr.Local("manager"))
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("Whoami created state directory %s (err %v)", root, err)
	}
}

func TestResolverUpstreamUsesInstallationID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(path, []byte("[self]\nid = \"testinstallationid\"\n"), 0o644); err != nil {
		t.Fatalf("write machines.toml: %v", err)
	}
	r := caller.Resolver{
		Harnesses: harness.Default(),
		Machines:  &machine.Registry{Path: path, Kinds: machine.DefaultKinds()},
	}
	got, err := r.Upstream(addr.Local("asker"))
	if err != nil {
		t.Fatalf("Upstream: %v", err)
	}
	want := addr.Address{Machine: "testinstallationid", Agent: "asker", Upstream: true}
	if got != want {
		t.Fatalf("Upstream = %v, want %v", got, want)
	}

	_, err = r.Upstream(addr.Address{Machine: "rpi", Agent: "asker"})
	if !errors.Is(err, caller.ErrNotLocalAgent) {
		t.Fatalf("Upstream(remote) error = %v, want ErrNotLocalAgent", err)
	}
	if wantErr := "recado://rpi/asker is not an agent on this machine"; err == nil || err.Error() != wantErr {
		t.Fatalf("Upstream(remote) error = %v, want %q", err, wantErr)
	}
}

func TestResolverUpstreamUsesCoreDefaultRegistry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(path, []byte("[self]\nid = \"fromdefault\"\n"), 0o644); err != nil {
		t.Fatalf("write machines.toml: %v", err)
	}
	t.Setenv("XDG_CONFIG_HOME", dir)
	r := caller.Resolver{
		Harnesses: harness.Default(),
		Env:       []string{"XDG_CONFIG_HOME=/elsewhere"},
	}
	got, err := r.Upstream(addr.Local("asker"))
	if err != nil {
		t.Fatalf("Upstream: %v", err)
	}
	want := addr.Address{Machine: "fromdefault", Agent: "asker", Upstream: true}
	if got != want {
		t.Fatalf("Upstream = %v, want %v", got, want)
	}
}
