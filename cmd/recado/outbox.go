package main

import (
	"errors"
	"time"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/store"
)

func (a *app) newOutboxCmd() *cobra.Command {
	var host string
	var after int64
	var follow bool
	cmd := &cobra.Command{
		Use: "outbox", Short: "Read upstream messages for a host", Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			if _, err := addr.Parse("recado+upstream://" + host + "/agent"); err != nil {
				return usagef("invalid --host %q", host)
			}
			st, err := a.store()
			if err != nil {
				return err
			}
			for {
				end, err := st.WriteOutboxBatch(cmd.OutOrStdout(), after, host, jsonFlag(cmd), follow)
				// The reader has been told to start over: there is nothing to follow.
				if errors.Is(err, store.ErrOutboxCursorRefused) {
					return nil
				}
				if err != nil {
					return err
				}
				after = end
				if !follow {
					return nil
				}
				timer := time.NewTimer(200 * time.Millisecond)
				select {
				case <-cmd.Context().Done():
					timer.Stop()
					return nil
				case <-timer.C:
				}
			}
		}),
	}
	cmd.Flags().StringVar(&host, "host", "", "upstream host to read")
	cmd.Flags().Int64Var(&after, "after", 0, "start after this byte offset")
	cmd.Flags().BoolVar(&follow, "follow", false, "stream new outbox lines")
	return cmd
}
