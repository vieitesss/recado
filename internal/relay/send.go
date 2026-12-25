package relay

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
)

// EnrollError says a message was delivered, but enrolling its Sender or
// starting the Relay that brings replies back failed.
type EnrollError struct {
	Machine string
	Err     error
}

func (e *EnrollError) Error() string {
	return fmt.Sprintf("message delivered, but replies from %s may not arrive by themselves: %v", e.Machine, e.Err)
}

func (e *EnrollError) Unwrap() error { return e.Err }

// Send delivers env and, for an outward remote route, enrolls its Sender.
// If only enrollment fails, the Result is that of the delivery and the error is
// an *EnrollError.
func (r Relay) Send(env envelope.Envelope) (deliver.Result, error) {
	return r.enroll(r.Delivery.Deliver(env))
}

// Reply answers a message and enrolls the Sender for an outward remote route.
func (r Relay) Reply(from addr.Address, query, body string, attachments ...envelope.Attachment) (deliver.Result, error) {
	return r.enroll(r.Delivery.Reply(from, query, body, attachments...))
}

func (r Relay) enroll(res deliver.Result, err error) (deliver.Result, error) {
	if err != nil {
		return deliver.Result{}, err
	}
	to := res.Message.Envelope.To
	if !to.IsLocal() && !to.Upstream {
		if err = r.Enroll(to.Machine, res.Message.Envelope.From.Agent); err != nil {
			return res, &EnrollError{Machine: to.Machine, Err: err}
		}
	}
	return res, nil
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
