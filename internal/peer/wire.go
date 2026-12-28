package peer

import (
	"errors"
	"time"
)

const (
	messagePath = "/v1/messages"

	// MaxEnvelopeBytes is the largest request body a Peer accepts or sends.
	MaxEnvelopeBytes = 8 << 20

	defaultHeaderTimeout = 10 * time.Second
	defaultBodyTimeout   = 30 * time.Second
)

// Refusal codes a Peer sends and a client reports.
const (
	refusedRecipient = "recipient"
	refusedInvalid   = "invalid"
	refusedTooLarge  = "too_large"
	refusedSender    = "sender"
)

var (
	// ErrKey means the TLS handshake failed on a key check.
	ErrKey = errors.New("peer key handshake failed")
	// ErrUnreachable means the Peer could not be reached at the network level.
	ErrUnreachable = errors.New("peer unreachable")
)

type ackResponse struct {
	ID string `json:"id"`
}

type refusalResponse struct {
	Refused string `json:"refused"`
	Reason  string `json:"reason"`
}
