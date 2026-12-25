package store_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/store"
)

type outboxWireFrame struct {
	Offset   int64           `json:"offset"`
	Envelope json.RawMessage `json:"envelope"`
	CaughtUp bool            `json:"caught_up"`
}

func outboxAttachmentsEnv(t *testing.T, withFiles bool) envelope.Envelope {
	t.Helper()
	to, err := addr.Parse("recado+upstream://host/manager")
	if err != nil {
		t.Fatal(err)
	}
	env, err := envelope.New(addr.Local("worker"), to, envelope.KindMessage, "the text", nil)
	if err != nil {
		t.Fatal(err)
	}
	if withFiles {
		env.Attachments = []envelope.Attachment{
			{Name: "notes.txt", Data: []byte("secret notes")},
			{Name: "raw.bin", Data: []byte{0, 1, 2, 255}},
		}
	}
	return env
}

func writeOutbox(t *testing.T, st *store.Store, jsonOutput, watermark, withAttachments bool) (string, int64) {
	t.Helper()
	var wire bytes.Buffer
	end, err := st.WriteOutboxBatch(&wire, 0, []string{"host"}, jsonOutput, watermark, true, withAttachments)
	if err != nil {
		t.Fatal(err)
	}
	return wire.String(), end
}

func decodedOutboxEnvelopes(t *testing.T, wire string, jsonOutput bool) ([]envelope.Envelope, []int64) {
	t.Helper()
	var envs []envelope.Envelope
	var offsets []int64
	if !jsonOutput {
		for _, line := range strings.Split(strings.TrimSpace(wire), "\n") {
			env, err := envelope.Decode([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			envs = append(envs, env)
		}
		return envs, offsets
	}
	for _, line := range strings.Split(strings.TrimSpace(wire), "\n") {
		var frame outboxWireFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		if len(frame.Envelope) == 0 {
			continue
		}
		env, err := envelope.Decode(frame.Envelope)
		if err != nil {
			t.Fatal(err)
		}
		envs = append(envs, env)
		offsets = append(offsets, frame.Offset)
	}
	return envs, offsets
}

func TestOutboxWithoutFlagLeavesAttachmentsOutForEveryOutputForm(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := outboxAttachmentsEnv(t, true)
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(st.Root(), "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	wantBody := env.Body + "\n\n[recado] attachments left out: \"notes.txt\", \"raw.bin\" (update recado on the receiving machine to receive them)."
	for _, tc := range []struct {
		name            string
		json, watermark bool
	}{
		{name: "json follow", json: true, watermark: true},
		{name: "json one-shot", json: true, watermark: false},
		{name: "plain", json: false, watermark: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, end := writeOutbox(t, st, tc.json, tc.watermark, false)
			fullWire, fullEnd := writeOutbox(t, st, tc.json, tc.watermark, true)
			if end != fullEnd {
				t.Fatalf("end with flag=%d, without=%d", fullEnd, end)
			}
			if strings.Contains(wire, `"data"`) || strings.Contains(wire, "secret notes") {
				t.Fatalf("output without flag leaked attachment data: %s", wire)
			}
			envs, offsets := decodedOutboxEnvelopes(t, wire, tc.json)
			fullEnvs, fullOffsets := decodedOutboxEnvelopes(t, fullWire, tc.json)
			if len(envs) != 1 || len(fullEnvs) != 1 {
				t.Fatalf("envelopes with flag=%d without=%d", len(fullEnvs), len(envs))
			}
			got := envs[0]
			if got.ID != env.ID || len(got.Attachments) != 0 || got.Body != wantBody {
				t.Fatalf("emitted envelope id=%q body=%q attachments=%+v, want id %q and note after text",
					got.ID, got.Body, got.Attachments, env.ID)
			}
			if !strings.Contains(got.Body, "notes.txt") || !strings.Contains(got.Body, "raw.bin") ||
				!strings.Contains(got.Body, "update recado on the receiving machine") {
				t.Fatalf("note = %q, want file names and update advice", got.Body)
			}
			if tc.json && (len(offsets) != 1 || offsets[0] != fullOffsets[0]) {
				t.Fatalf("offsets without flag=%v with flag=%v", offsets, fullOffsets)
			}
			if tc.json {
				var frame map[string]json.RawMessage
				if err := json.Unmarshal([]byte(strings.Split(wire, "\n")[0]), &frame); err != nil {
					t.Fatal(err)
				}
				if _, ok := frame["attachments"]; ok {
					t.Fatalf("frame carries attachments: %s", wire)
				}
				var raw map[string]json.RawMessage
				if err := json.Unmarshal(frame["envelope"], &raw); err != nil {
					t.Fatal(err)
				}
				if _, ok := raw["attachments"]; ok {
					t.Fatalf("envelope carries attachments: %s", frame["envelope"])
				}
			}
			if full := fullEnvs[0]; len(full.Attachments) != 2 || string(full.Attachments[0].Data) != "secret notes" || full.Body != env.Body {
				t.Fatalf("with flag envelope = %+v, want attachment bytes and original text", full)
			}
		})
	}
	after, err := os.ReadFile(filepath.Join(st.Root(), "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("emitting without flag changed the stored outbox")
	}
}

func TestOutboxWithFlagCarriesAttachmentBytes(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := outboxAttachmentsEnv(t, true)
	if err := st.AppendOutbox(env); err != nil {
		t.Fatal(err)
	}
	for _, jsonOutput := range []bool{true, false} {
		wire, _ := writeOutbox(t, st, jsonOutput, jsonOutput, true)
		if !strings.Contains(wire, `"name":"notes.txt"`) || !strings.Contains(wire, `"data":"c2VjcmV0IG5vdGVz"`) {
			t.Fatalf("json=%v output = %s, want attachment bytes", jsonOutput, wire)
		}
		envs, _ := decodedOutboxEnvelopes(t, wire, jsonOutput)
		if len(envs) != 1 || len(envs[0].Attachments) != 2 || bytes.Equal(envs[0].Attachments[0].Data, []byte{}) {
			t.Fatalf("json=%v envelopes = %+v", jsonOutput, envs)
		}
		if strings.Contains(envs[0].Body, "attachments left out") {
			t.Fatalf("json=%v added a left-out note: %q", jsonOutput, envs[0].Body)
		}
	}
}
