package main

import (
	"time"

	"github.com/spf13/cobra"
	"github.com/vieitesss/recado/internal/addr"
)

func (a *app) newOutboxCmd() *cobra.Command {
	var hosts []string
	var after int64
	var follow bool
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
			for {
				end, err := st.WriteOutboxBatch(cmd.OutOrStdout(), after, hosts, jsonFlag(cmd), follow)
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
	cmd.Flags().StringArrayVar(&hosts, "host", nil, "upstream machine name to read (repeatable)")
	cmd.Flags().Int64Var(&after, "after", 0, "start after this byte offset")
	cmd.Flags().BoolVar(&follow, "follow", false, "stream new outbox lines")
	return cmd
}
