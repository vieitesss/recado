package relay

import (
	"encoding/json"
	"strings"

	"github.com/vieitesss/recado/internal/envelope"
)

// Until issue #50 replaces this, drop pulled attachments before anything uses the envelope.
func decodePulledEnvelope(raw json.RawMessage) (envelope.Envelope, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return envelope.Decode(raw)
	}
	for key := range fields {
		if strings.EqualFold(key, "attachments") {
			delete(fields, key)
		}
	}
	clean, err := json.Marshal(fields)
	if err != nil {
		return envelope.Envelope{}, err
	}
	return envelope.Decode(clean)
}
