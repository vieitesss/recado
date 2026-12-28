// Package agents lists the agents of this Machine or of a configured one, with
// their Rex sessions.
package agents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/remote"
	"github.com/vieitesss/recado/internal/store"
)

// Agent describes an agent on any Machine, as `recado agents --json` prints it.
// Older recados on other Machines read that JSON.
type Agent struct {
	ID          string       `json:"id"`
	Address     string       `json:"address"`
	Name        string       `json:"name,omitempty"`
	Harness     string       `json:"harness"`
	PID         int          `json:"pid"`
	Live        bool         `json:"live"`
	State       string       `json:"state,omitempty"`
	CWD         string       `json:"cwd,omitempty"`
	LaunchedBy  string       `json:"launched_by,omitempty"`
	Model       string       `json:"model,omitempty"`
	Started     string       `json:"started,omitempty"`
	StateTS     string       `json:"state_ts,omitempty"`
	RexSession  string       `json:"rex_session,omitempty"`
	RexBlock    string       `json:"rex_block,omitempty"`
	RexLabel    string       `json:"rex_label,omitempty"`
	Unread      *int         `json:"unread,omitempty"`
	LastMessage *LastMessage `json:"last_message,omitempty"`
}

// LastMessage is the newest message in an agent's Mailbox, as the listing
// reports it: who sent it, when, and the shortened first line of its text.
type LastMessage struct {
	From string `json:"from"`
	Time string `json:"time"`
	Text string `json:"text"`
}

// Lister says where a listing reads from. The zero Lister reads what the recado
// command reads.
type Lister struct {
	Root     string            // state directory; empty is store.DefaultRoot
	Machines *machine.Registry // nil is machine.Default
	Rex      Rex
	Stderr   io.Writer // receives warnings from a remote agents command
}

// List returns the agents of the Machine named machineName, where "" and
// addr.LocalMachine are this one, and the gone ones only withGone. An agent of
// this Machine whose registry entry is damaged is left out and its
// *store.DamagedError is in damaged. It stops when ctx ends.
func (l Lister) List(ctx context.Context, machineName string, withGone bool) (list []Agent, damaged []error, err error) {
	if addr.IsLocalMachine(machineName) {
		list, damaged, err = l.local(ctx, withGone)
	} else {
		list, err = l.remote(ctx, machineName, withGone)
	}
	if err != nil {
		return nil, nil, err
	}
	shown := make([]Agent, 0, len(list))
	for _, a := range list {
		if !a.Live {
			if !withGone {
				continue
			}
			a.State = ""
			a.StateTS = ""
		}
		shown = append(shown, a)
	}
	return shown, damaged, nil
}

func (l Lister) local(ctx context.Context, withGone bool) ([]Agent, []error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root := l.Root
	if root == "" {
		var err error
		if root, err = store.DefaultRoot(); err != nil {
			return nil, nil, err
		}
	}
	st := store.At(root)
	var archived func(string) bool
	if withGone {
		archived = store.Every
	}
	entries, damaged, err := st.List(archived)
	if err != nil {
		return nil, nil, err
	}
	shown := make([]store.Agent, 0, len(entries))
	for _, e := range entries {
		if withGone || e.Live() {
			shown = append(shown, e)
		}
	}
	entries = shown
	rexSessions := l.Rex.rexSessions(ctx, entries)
	list := make([]Agent, 0, len(entries))
	for _, e := range entries {
		started := ""
		if !e.Started.IsZero() {
			started = envelope.FormatTime(e.Started)
		}
		unread, last := mailboxSummary(st, e.ID)
		list = append(list, Agent{
			ID: e.ID, Address: addr.Local(e.ID).String(), Name: e.Display, Harness: e.Harness,
			PID: e.PID, Live: e.Live(), State: string(e.State), CWD: e.CWD,
			LaunchedBy: e.LaunchedBy, Model: e.Model, Started: started, StateTS: e.StateTS,
			RexSession: rexSessions[e.ID].ID, RexBlock: e.RexBlock, RexLabel: rexSessions[e.ID].Label,
			Unread: unread, LastMessage: last,
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return list, damaged, nil
}

// mailboxSummary reads id's Mailbox without claiming or changing anything. A
// missing Mailbox is readable and empty; a damaged one gives no fields rather
// than breaking the listing.
func mailboxSummary(st *store.Store, id string) (*int, *LastMessage) {
	zero := 0
	msgs, err := st.ReadOnlyMailbox(id)
	if errors.Is(err, os.ErrNotExist) {
		return &zero, nil
	}
	if err != nil {
		return nil, nil
	}
	unread := 0
	for _, msg := range msgs {
		if msg.State != store.StateRead {
			unread++
		}
	}
	var last *LastMessage
	if len(msgs) > 0 {
		env := msgs[len(msgs)-1].Envelope
		last = &LastMessage{
			From: env.From.String(),
			Time: envelope.FormatTime(env.TS),
			Text: ShortText(env.Body),
		}
	}
	return &unread, last
}

// ShortText returns the first line of s with escape sequences and control
// characters removed, cut to at most 120 characters. It comes from other
// agents and lands in a terminal.
func ShortText(s string) string {
	const max = 120
	// A bounded first line is all ShortText can use; a huge body must not be
	// converted to runes in full.
	s = cutPrefix(s, max*32)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = stripEscapes(s)
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				space = true
			}
			continue
		}
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := []rune(b.String())
	if len(out) <= max {
		return string(out)
	}
	out = out[:max-1]
	for len(out) > 0 && out[len(out)-1] == ' ' {
		out = out[:len(out)-1]
	}
	return string(out) + "…"
}

// cutPrefix returns the longest prefix of s that fits in limit bytes and ends
// on a rune boundary.
func cutPrefix(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	end := 0
	for end < len(s) {
		_, size := utf8.DecodeRuneInString(s[end:])
		if end+size > limit {
			break
		}
		end += size
	}
	return s[:end]
}

func stripEscapes(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i := 0; i < len(rs); {
		r := rs[i]
		switch {
		case r == 0x1b:
			i += 1 + skipEscape(rs[i+1:])
		case r == 0x9b:
			i += 1 + skipCSI(rs[i+1:])
		case r == 0x90 || r == 0x98 || r == 0x9d || r == 0x9e || r == 0x9f:
			i += 1 + skipString(rs[i+1:])
		default:
			b.WriteRune(r)
			i++
		}
	}
	return b.String()
}

func skipEscape(rs []rune) int {
	if len(rs) == 0 {
		return 0
	}
	switch rs[0] {
	case '[':
		return 1 + skipCSI(rs[1:])
	case ']', 'P', 'X', '^', '_':
		return 1 + skipString(rs[1:])
	}
	n := 0
	for n < len(rs) && rs[n] >= 0x20 && rs[n] <= 0x2f {
		n++
	}
	if n < len(rs) {
		n++
	}
	return n
}

func skipCSI(rs []rune) int {
	for n, r := range rs {
		if r >= 0x40 && r <= 0x7e {
			return n + 1
		}
	}
	return len(rs)
}

func skipString(rs []rune) int {
	for n, r := range rs {
		switch {
		case r == 0x07:
			return n + 1
		case r == 0x1b && n+1 < len(rs) && rs[n+1] == '\\':
			return n + 2
		case r == 0x9c:
			return n + 1
		}
	}
	return len(rs)
}

// remote asks machineName's recado, whose registry decides liveness, names and
// Rex labels.
func (l Lister) remote(ctx context.Context, machineName string, withGone bool) ([]Agent, error) {
	registry := l.Machines
	if registry == nil {
		var err error
		if registry, err = machine.Default(); err != nil {
			return nil, err
		}
	}
	var response struct {
		Agents []Agent `json:"agents"`
	}
	if err := (remote.Client{Machines: registry, Stderr: l.Stderr}).Agents(ctx, machineName, withGone, &response); err != nil {
		return nil, err
	}
	for i := range response.Agents {
		id := response.Agents[i].ID
		if !addr.ValidID(id) {
			return nil, remote.InvalidResponse(machineName, "agents", fmt.Errorf("agent id %q", id))
		}
		response.Agents[i].Address = addr.Address{Machine: machineName, Agent: id}.String()
	}
	return response.Agents, nil
}
