package main

import (
	"errors"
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
		Use: "outbox", Short: "Read upstream messages for a machine's names", Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			if len(hosts) == 0 {
				return usagef("--host is required")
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
			st.SetOutboxWarning(cmd.ErrOrStderr())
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
