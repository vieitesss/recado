package relay

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
)

// EnrollError says a message was delivered, but enrolling its Sender or
// starting the Relay that brings replies back failed.
type EnrollError = deliver.EnrollError

// Send delivers env and, for a route that needs it, enrolls its Sender.
// If only enrollment fails, the Result is that of the delivery and the error is
// an *EnrollError.
func (r Relay) Send(env envelope.Envelope) (deliver.Result, error) {
	return r.Delivery.Send(env, r.Enroll)
}

// Reply answers a message and enrolls the Sender for a route that needs it.
func (r Relay) Reply(from addr.Address, query, body string, attachments ...envelope.Attachment) (deliver.Result, error) {
	return r.Delivery.ReplyWith(from, query, body, r.Enroll, attachments...)
}

// startDetached launches a detached relay for machine under root's state directory.
func startDetached(root, machine string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, "relay", machine)
	cmd.Env = append(os.Environ(), "RECADO_STATE_DIR="+root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
