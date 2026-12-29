package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/store"
)

// A follow looks for new messages every outboxPoll, and while there are none it
// writes a watermark every outboxHeartbeat.
const outboxPoll = 200 * time.Millisecond

// A variable so that a test can put the heartbeat out of reach.
var outboxHeartbeat = 2 * time.Second

func (a *app) newOutboxCmd() *cobra.Command {
	var hosts []string
	var after int64
	var follow, attachments bool
	cmd := &cobra.Command{
		Use: "outbox", Short: "List held messages, or read upstream messages for a machine's names",
		Long: `Without --host, list the messages held for Peers: id, sender, recipient, age and last error.
With --host, read upstream messages for a machine's names.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			if len(hosts) == 0 {
				return a.listHeldOutbox(cmd)
			}
			for _, host := range hosts {
				if _, err := addr.Parse("recado+upstream://" + host + "/agent"); err != nil {
					return usagef("invalid --host %q", host)
				}
			}
			st, err := a.store()
			if err != nil {
				return err
			}
			st.Warn = cmd.ErrOrStderr()
			// An idle follow still writes a watermark now and then: a failed write
			// is how this process learns that the connection is gone.
			var sent time.Time
			for {
				due := time.Since(sent) >= outboxHeartbeat
				end, err := st.WriteOutboxBatch(cmd.OutOrStdout(), after, hosts, jsonFlag(cmd), follow, due, attachments)
				// The reader has been told to start over: there is nothing to follow.
				if errors.Is(err, store.ErrOutboxCursorRefused) {
					return nil
				}
				if err != nil {
					return err
				}
				if due || end != after {
					sent = time.Now()
				}
				after = end
				if !follow {
					return nil
				}
				timer := time.NewTimer(outboxPoll)
				select {
				case <-cmd.Context().Done():
					timer.Stop()
					return nil
				case <-timer.C:
				}
			}
		}),
	}
	cmd.Flags().StringArrayVar(&hosts, "host", nil, "upstream machine name to read (repeatable)")
	cmd.Flags().Int64Var(&after, "after", 0, "start after this byte offset")
	cmd.Flags().BoolVar(&follow, "follow", false, "stream new outbox lines")
	cmd.Flags().BoolVar(&attachments, "attachments", false, "include attachment bytes in emitted envelopes")
	_ = cmd.Flags().MarkHidden("attachments")
	return cmd
}

type heldOutboxView struct {
	ID        string `json:"id"`
	Sender    string `json:"sender"`
	Recipient string `json:"recipient"`
	Age       string `json:"age"`
	LastError string `json:"last_error"`
}

func heldAge(now, at time.Time) string {
	age := now.Sub(at)
	if age < 0 {
		age = 0
	}
	return age.Truncate(time.Second).String()
}

func (a *app) listHeldOutbox(cmd *cobra.Command) error {
	st, err := a.store()
	if err != nil {
		return err
	}
	st.Warn = cmd.ErrOrStderr()
	msgs, err := st.ListHeld()
	if err != nil {
		return err
	}
	machines, err := a.machineRegistry()
	if err != nil {
		return err
	}
	// Without the Peers the messages are still listed, with their own errors.
	peers, peersErr := machines.ListPeers()
	if peersErr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", peersErr)
	}
	pinned, pinnedIDs := map[string]string{}, map[string]bool{}
	for _, p := range peers {
		pinned[p.Name], pinnedIDs[p.ID] = p.ID, true
	}
	now := a.nowTime()
	views := make([]heldOutboxView, 0, len(msgs))
	for _, m := range msgs {
		switch to := m.Envelope.To; {
		case to.Upstream && peersErr == nil && !pinnedIDs[to.Machine]:
			m.LastError = fmt.Sprintf("no machine is pinned with permanent id %q, so this message is not sent", to.Machine)
		case !to.Upstream && pinned[to.Machine] != "" && pinned[to.Machine] != m.PeerID:
			m.LastError = fmt.Sprintf("machine %q is now pinned with another permanent id, so this message is not sent", to.Machine)
		}
		views = append(views, heldOutboxView{
			ID:        m.Envelope.ID,
			Sender:    m.Envelope.From.String(),
			Recipient: m.Envelope.To.String(),
			Age:       heldAge(now, m.HeldAt),
			LastError: m.LastError,
		})
	}
	if jsonFlag(cmd) {
		return printJSON(cmd.OutOrStdout(), struct {
			Held []heldOutboxView `json:"held"`
		}{views})
	}
	if len(views) == 0 {
		return nil
	}
	t := newTable(cmd.OutOrStdout(), "ID", "SENDER", "RECIPIENT", "AGE", "LAST ERROR")
	for _, v := range views {
		t.row(v.ID, v.Sender, v.Recipient, v.Age, v.LastError)
	}
	return t.Flush()
}
