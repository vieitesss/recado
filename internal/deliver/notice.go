package deliver

import (
	"errors"
	"fmt"
	"strings"

	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

// NoticeReason is the safe explanation sent back for an envelope refused with
// cause. A Relay's record keeps the raw cause, which can name local state.
func NoticeReason(env envelope.Envelope, cause error) string {
	if errors.Is(cause, store.ErrAmbiguousName) {
		return ambiguousNoticeReason(env)
	}
	var damaged *store.DamagedError
	if errors.As(cause, &damaged) {
		return damagedNoticeReason(env)
	}
	return cause.Error()
}

// RecordedNoticeReason turns the raw reason kept in an undeliverable record
// into the safe explanation sent back to its sender.
func RecordedNoticeReason(env envelope.Envelope, reason string) string {
	switch {
	case strings.HasPrefix(reason, store.ErrAmbiguousName.Error()):
		return ambiguousNoticeReason(env)
	case strings.HasPrefix(reason, "damaged registry entry:"):
		return damagedNoticeReason(env)
	default:
		return reason
	}
}

func ambiguousNoticeReason(env envelope.Envelope) string {
	// The cause lists local agents and their directories, which are not the
	// other machine's to know. The Relay's own record keeps them.
	return fmt.Sprintf("%v %q: it matches more than one agent; send to the agent's full id", store.ErrAmbiguousName, env.To.Agent)
}

func damagedNoticeReason(env envelope.Envelope) string {
	// The cause names the local registry file, which is not the other
	// machine's to know. The Relay's own record keeps it.
	return fmt.Sprintf("the registry entry for agent %q is damaged", env.To.Agent)
}
