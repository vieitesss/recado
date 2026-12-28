package relay

import (
	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
)

// Send delivers env and, for a route that needs it, enrolls its Sender.
// If only enrollment fails, the Result is that of the delivery and the error is
// a *deliver.EnrollError.
func (r Relay) Send(env envelope.Envelope) (deliver.Result, error) {
	return r.Delivery.Send(env, r.Enroll)
}

// Reply answers a message and enrolls the Sender for a route that needs it.
func (r Relay) Reply(from addr.Address, query, body string, attachments ...envelope.Attachment) (deliver.Result, error) {
	return r.Delivery.Reply(from, query, body, r.Enroll, attachments...)
}
