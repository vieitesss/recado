package deliver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

func commandRegistry(t *testing.T, script string) *machine.Registry {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-ssh.sh")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	reg := &machine.Registry{
		Path:  filepath.Join(dir, "machines.toml"),
		Kinds: map[string]machine.Kind{"fake": func(string) []string { return []string{path} }},
	}
	if err := reg.Add("rpi", "fake", "rpi"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SelfID(); err != nil {
		t.Fatal(err)
	}
	return reg
}

func commandScript(id, delivered string) string {
	return fmt.Sprintf(`#!/bin/sh
cat >> %q
printf '{"delivered":[{"id":%q,"short":"remote-short","to":"recado://local/worker","pushed":true,"gone":true}]}'
`, delivered, id)
}

func TestOutboundRoutes(t *testing.T) {
	type enrollment struct{ machine, id string }
	cases := []struct {
		name              string
		entry             string // "send" or "accept"
		fromLocal         bool
		to                string
		kind              string
		attach            bool
		registerWorker    bool
		corruptReceipts   bool
		outboxFailure     bool
		remoteFailure     bool
		remoteAfterWrite  bool
		enrollErr         error
		noEnroller        bool
		wantRoute         OutboundRoute
		wantErr           string
		wantMessage       bool
		wantState         store.MessageState
		wantPushed        bool
		wantGone          bool
		wantMailbox       bool
		wantOutbox        bool
		wantDelivered     bool
		wantEnrollCalls   int
		wantEnrollMachine string
		wantEnrollAgent   string
		wantEnrollErr     string
	}{
		{
			name: "mailbox success without attachments", entry: "send", fromLocal: true,
			to: "recado://local/worker", registerWorker: true,
			wantRoute: RouteMailbox, wantMessage: true, wantState: store.StateStored,
			wantGone: true, wantMailbox: true,
		},
		{
			name: "mailbox success with attachments", entry: "send", fromLocal: true,
			to: "recado://local/worker", attach: true, registerWorker: true,
			wantRoute: RouteMailbox, wantMessage: true, wantState: store.StateStored,
			wantGone: true, wantMailbox: true,
		},
		{
			name: "mailbox success from a non-local sender", entry: "send", fromLocal: false,
			to: "recado://local/worker", registerWorker: true,
			wantRoute: RouteMailbox, wantMessage: true, wantState: store.StateStored,
			wantGone: true, wantMailbox: true,
		},
		{
			name: "mailbox failure unknown recipient", entry: "send", fromLocal: true,
			to:        "recado://local/worker",
			wantRoute: RouteMailbox, wantErr: "unknown agent",
		},
		{
			name: "mailbox failure after storing", entry: "send", fromLocal: true,
			to: "recado://local/worker", registerWorker: true, corruptReceipts: true,
			wantRoute: RouteMailbox, wantErr: "receipts", wantMessage: true,
			wantGone: true, wantMailbox: true,
		},
		{
			name: "outbox success without attachments", entry: "send", fromLocal: true,
			to:        "recado+upstream://host/worker",
			wantRoute: RouteOutbox, wantMessage: true, wantState: store.StateStored, wantOutbox: true,
		},
		{
			name: "outbox success with attachments", entry: "send", fromLocal: true,
			to: "recado+upstream://host/worker", attach: true,
			wantRoute: RouteOutbox, wantMessage: true, wantState: store.StateStored, wantOutbox: true,
		},
		{
			name: "outbox failure from a non-local sender", entry: "send", fromLocal: false,
			to:        "recado+upstream://host/worker",
			wantRoute: RouteOutbox, wantErr: "sender must be local for upstream send",
		},
		{
			name: "outbox failure from a non-local sender with attachments", entry: "send", fromLocal: false,
			to: "recado+upstream://host/worker", attach: true,
			wantRoute: RouteOutbox, wantErr: "sender must be local for upstream send",
		},
		{
			name: "outbox failure writing", entry: "send", fromLocal: true,
			to: "recado+upstream://host/worker", outboxFailure: true,
			wantRoute: RouteOutbox, wantErr: "outbox.jsonl",
		},
		{
			name: "command success sends and enrolls", entry: "send", fromLocal: true,
			to:        "recado://rpi/worker",
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
			wantEnrollCalls: 1, wantEnrollMachine: "rpi", wantEnrollAgent: "manager",
		},
		{
			name: "command success with attachments sends and enrolls", entry: "send", fromLocal: true,
			to: "recado://rpi/worker", attach: true,
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
			wantEnrollCalls: 1, wantEnrollMachine: "rpi", wantEnrollAgent: "manager",
		},
		{
			name: "command failure from a non-local sender", entry: "send", fromLocal: false,
			to:        "recado://rpi/worker",
			wantRoute: RouteCommand, wantErr: "sender must be local for remote send",
		},
		{
			name: "command failure from a non-local sender with attachments", entry: "send", fromLocal: false,
			to: "recado://rpi/worker", attach: true,
			wantRoute: RouteCommand, wantErr: "sender must be local for remote send",
		},
		{
			name: "command failure remote delivery", entry: "send", fromLocal: true,
			to: "recado://rpi/worker", remoteFailure: true,
			wantRoute: RouteCommand, wantErr: "transport failed",
		},
		{
			name: "command failure after the remote stored the message", entry: "send", fromLocal: true,
			to: "recado://rpi/worker", remoteAfterWrite: true,
			wantRoute: RouteCommand, wantErr: "transport failed", wantDelivered: true,
		},
		{
			name: "command sends and enrollment fails", entry: "send", fromLocal: true,
			to: "recado://rpi/worker", enrollErr: errors.New("disk full"),
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
			wantEnrollCalls: 1, wantEnrollMachine: "rpi", wantEnrollAgent: "manager",
			wantEnrollErr: "message delivered, but replies from rpi may not arrive by themselves: disk full",
		},
		{
			name: "command send without an enroller reports the gap", entry: "send", fromLocal: true,
			to: "recado://rpi/worker", noEnroller: true,
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
			wantEnrollErr: "message delivered, but replies from rpi may not arrive by themselves: sender enrollment is not configured",
		},
		{
			name: "command pass on neither sends nor enrolls", entry: "accept", fromLocal: true,
			to:        "recado://rpi/worker",
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
		},
		{
			name: "command notice send goes out without enrolling", entry: "send", fromLocal: true,
			to: "recado://rpi/worker", kind: envelope.KindUndeliverable,
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
		},
		{
			name: "command notice pass on goes out without enrolling", entry: "accept", fromLocal: true,
			to: "recado://rpi/worker", kind: envelope.KindUndeliverable,
			wantRoute: RouteCommand, wantMessage: true, wantState: store.StateQueued,
			wantPushed: true, wantGone: true, wantDelivered: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, false)
			if tc.registerWorker {
				f.register(t, "worker", deadPID, "")
			}
			if tc.corruptReceipts {
				corruptReceipts(t, f, "worker")
			}
			if tc.outboxFailure {
				if err := os.Mkdir(filepath.Join(f.st.Root(), "outbox.jsonl"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			from := addr.Local("manager")
			if !tc.fromLocal {
				from = addr.Address{Machine: "other", Agent: "manager"}
			}
			to, err := addr.Parse(tc.to)
			if err != nil {
				t.Fatal(err)
			}
			kind := tc.kind
			if kind == "" {
				kind = envelope.KindMessage
			}
			env, err := envelope.New(from, to, kind, "hello", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.attach {
				env.Attachments = []envelope.Attachment{{Name: "report.txt", Path: "/tmp/report.txt", Data: []byte("payload")}}
			}
			delivered := filepath.Join(t.TempDir(), "delivered.jsonl")
			if tc.wantRoute == RouteCommand {
				script := commandScript(env.ID, delivered)
				if tc.remoteFailure {
					script = "#!/bin/sh\ncat >/dev/null\nprintf 'boom\\n' >&2\nexit 255\n"
				}
				if tc.remoteAfterWrite {
					script = fmt.Sprintf(`#!/bin/sh
cat >> %q
printf 'boom\n' >&2
exit 255
`, delivered)
				}
				f.svc.Machines = commandRegistry(t, script)
			}
			var enrolled []enrollment
			enroller := func(machine, id string) error {
				enrolled = append(enrolled, enrollment{machine, id})
				return tc.enrollErr
			}

			var res Result
			switch tc.entry {
			case "send":
				if tc.noEnroller {
					res, err = f.svc.Send(env, nil)
				} else {
					res, err = f.svc.Send(env, enroller)
				}
			case "accept":
				ans := f.svc.Accept(env, UnknownMachine, Route{})
				if ans.Outcome != Accepted {
					t.Fatalf("Accept = %+v, want accepted", ans)
				}
				res, err = ans.Result, ans.Err
			default:
				t.Fatalf("unknown entry %q", tc.entry)
			}

			wantErr := tc.wantErr
			if tc.wantEnrollErr != "" {
				wantErr = tc.wantEnrollErr
				var enrollmentErr *EnrollError
				if !errors.As(err, &enrollmentErr) || enrollmentErr.Machine != "rpi" {
					t.Errorf("err = %v, want *EnrollError for rpi", err)
				}
			}
			if wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("error = %v, want %q", err, wantErr)
			}
			if got := res.Message.Envelope.ID != ""; got != tc.wantMessage {
				t.Errorf("has message = %t (id %q), want %t", got, res.Message.Envelope.ID, tc.wantMessage)
			}
			if tc.wantMessage && res.Message.Envelope.ID != env.ID {
				t.Errorf("message id = %q, want %q", res.Message.Envelope.ID, env.ID)
			}
			if tc.wantMessage && tc.wantErr == "" {
				if res.Message.State != tc.wantState {
					t.Errorf("state = %q, want %q", res.Message.State, tc.wantState)
				}
			}
			if res.Pushed != tc.wantPushed || res.Gone != tc.wantGone {
				t.Errorf("Pushed=%t Gone=%t, want Pushed=%t Gone=%t", res.Pushed, res.Gone, tc.wantPushed, tc.wantGone)
			}
			if got := f.st.MailboxHolds("worker", env.ID); got != tc.wantMailbox {
				t.Errorf("mailbox holds = %t, want %t", got, tc.wantMailbox)
			}
			if !tc.outboxFailure {
				batch, err := f.st.ReadOutbox(0, []string{"host"})
				if err != nil {
					t.Fatal(err)
				}
				if got := len(batch.Records) == 1; got != tc.wantOutbox {
					t.Errorf("outbox holds = %t, want %t", got, tc.wantOutbox)
				}
			}
			if len(enrolled) != tc.wantEnrollCalls {
				t.Errorf("enroll calls = %+v, want %d", enrolled, tc.wantEnrollCalls)
			}
			if tc.wantEnrollCalls > 0 {
				if got := enrolled[0]; got.machine != tc.wantEnrollMachine || got.id != tc.wantEnrollAgent {
					t.Errorf("enrolled = %+v, want machine %q id %q", got, tc.wantEnrollMachine, tc.wantEnrollAgent)
				}
			}
			if tc.wantDelivered {
				raw, err := os.ReadFile(delivered)
				if err != nil || !strings.Contains(string(raw), env.ID) {
					t.Errorf("delivered = %q, %v, want envelope %s", raw, err, env.ID)
				}
			}
			if tc.attach && tc.wantRoute == RouteOutbox && tc.wantMessage {
				attachments := res.Message.Envelope.Attachments
				if len(attachments) != 1 || attachments[0].Name != "report.txt" || attachments[0].Path != "" || string(attachments[0].Data) != "payload" {
					t.Errorf("outbox attachments = %+v, want bytes without local path", attachments)
				}
			}
			if tc.attach && tc.wantRoute == RouteMailbox && tc.wantMessage {
				msg, err := f.st.Resolve("worker", env.ID)
				if err != nil {
					t.Fatal(err)
				}
				attachments := msg.Envelope.Attachments
				if len(attachments) != 1 || attachments[0].Name != "report.txt" || attachments[0].Path != "/tmp/report.txt" || attachments[0].Data != nil {
					t.Errorf("mailbox attachments = %+v, want local path without bytes", attachments)
				}
			}
		})
	}
}

// A notice is generated by this machine, but rule 4 keeps it from enrolling:
// it goes out to a command-prefix machine and adds no Sender.
func TestUndeliverableNoticeToCommandPrefixGoesOutAndEnrollsNobody(t *testing.T) {
	f := setup(t, false)
	delivered := filepath.Join(t.TempDir(), "notice.jsonl")
	notice, err := envelope.New(
		addr.Local("worker"),
		addr.Address{Machine: "rpi", Agent: "manager"},
		envelope.KindUndeliverable,
		"Message 01J is undeliverable: unknown agent",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Machines = commandRegistry(t, commandScript(notice.ID, delivered))
	var enrolled []string
	if _, err := f.svc.Send(notice, func(machine, id string) error {
		enrolled = append(enrolled, machine+"/"+id)
		return nil
	}); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if len(enrolled) != 0 {
		t.Fatalf("enrolled = %v; want no enrollment", enrolled)
	}
	raw, err := os.ReadFile(delivered)
	if err != nil || !strings.Contains(string(raw), notice.ID) {
		t.Fatalf("delivered = %q, %v; want the notice to go out", raw, err)
	}
}
