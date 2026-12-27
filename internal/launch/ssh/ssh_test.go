package ssh_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/launch/ssh"
	"github.com/vieitesss/recado/internal/machine"
)

func TestCommandAndGitEnvUseTheCoreSSHOptions(t *testing.T) {
	prefix := machine.DefaultKinds()["ssh"]("rpi")
	options := prefix[1 : len(prefix)-1]

	cmd, err := ssh.Command(context.Background(), "rpi", "true")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := append(append([]string{}, prefix...), "true")
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Errorf("ssh.Command args = %q, want %q", cmd.Args, wantArgs)
	}

	t.Setenv("GIT_SSH_COMMAND", "")
	wantEnv := "GIT_SSH_COMMAND=ssh " + strings.Join(options, " ")
	found := false
	for _, entry := range ssh.GitEnv() {
		if entry == wantEnv {
			found = true
		}
	}
	if !found {
		t.Errorf("GitEnv() has no %q", wantEnv)
	}
}

func TestGitEnvKeepsTheUsersGITSSHCommand(t *testing.T) {
	const user = "ssh -o Custom=yes"
	t.Setenv("GIT_SSH_COMMAND", user)
	var got []string
	for _, entry := range ssh.GitEnv() {
		if strings.HasPrefix(entry, "GIT_SSH_COMMAND=") {
			got = append(got, entry)
		}
	}
	if !reflect.DeepEqual(got, []string{"GIT_SSH_COMMAND=" + user}) {
		t.Errorf("GitEnv() GIT_SSH_COMMAND entries = %q, want only the user's", got)
	}
}
