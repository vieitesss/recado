package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/agents"
	"github.com/vieitesss/recado/internal/store"
)

func (a *app) newInboxCmd() *cobra.Command {
	var (
		peek bool
		all  bool
		as   string
	)
	meta := metaFlag{}
	cmd := &cobra.Command{
		Use:   "inbox [--peek] [--all] [--meta k=v] [--as ADDR]",
		Short: "List an agent's messages",
		Long: `List the messages waiting for an agent, in arrival order.

By default inbox claims stored messages (records them queued), taking them out
of recado's delivery path: recovery and debugging, never the normal path.
--peek lists them without claiming; --all also lists messages already read.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, args []string) error {
			st, err := a.store()
			if err != nil {
				return err
			}
			target, err := a.target(as)
			if err != nil {
				return err
			}
			if !peek {
				release, err := st.LockDelivery(target.Agent)
				if err != nil {
					return err
				}
				defer release()
			}
			msgs, err := st.Mailbox(target.Agent, store.MailboxOptions{
				Meta: meta, ExcludeRead: !all, Claim: !peek,
			})
			if err != nil {
				return err
			}
			var out []message
			for _, msg := range msgs {
				view := viewMessage(msg)
				out = append(out, view)
			}

			if jsonFlag(cmd) {
				err = printJSON(cmd.OutOrStdout(), struct {
					Messages []message `json:"messages"`
				}{out})
			} else {
				err = printMessages(cmd.OutOrStdout(), out)
			}
			if err != nil {
				return err
			}
			if peek {
				return nil
			}
			ids := make([]string, len(msgs))
			for i, msg := range msgs {
				ids[i] = msg.Envelope.ID
			}
			return st.MarkHandedOver(target.Agent, ids)
		}),
	}
	cmd.Flags().BoolVar(&peek, "peek", false, "list without claiming the messages")
	cmd.Flags().BoolVar(&all, "all", false, "include messages already read")
	cmd.Flags().Var(meta, "meta", "only messages carrying this metadata (repeatable)")
	cmd.Flags().StringVar(&as, "as", "", "list this agent's mailbox, by id or name (default: whoami)")
	return cmd
}

func (a *app) newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status ID",
		Short: "Print a message's delivery state",
		Long: `Print where message ID is: stored, queued or read.

ID may be a short id or a full ULID; recado looks in every mailbox, because the
short id send printed belongs to the recipient's mailbox.`,
		Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			st, err := a.store()
			if err != nil {
				return err
			}
			msg, mailbox, err := st.ResolveAny(args[0])
			if err != nil {
				return err
			}
			view := viewMessage(msg)
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					ID      string `json:"id"`
					Short   string `json:"short"`
					State   string `json:"state"`
					Mailbox string `json:"mailbox"`
				}{ID: view.ID, Short: view.Short, State: view.State, Mailbox: mailbox})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", view.Short, view.State)
			return err
		}),
	}
}

func (a *app) newAgentsCmd() *cobra.Command {
	var (
		machine    string
		rexSession string
		state      string
		all        bool
	)
	cmd := &cobra.Command{
		Use:   "agents [--all] [--state busy|idle] [--machine NAME] [--rex-session NAME]",
		Short: "List registered agents",
		Long: `List the agents whose session is live; --all also lists those whose session
is gone.

A live agent's state is busy or idle, as its harness last reported; - when it
has not reported yet. A gone agent has no state. --state busy|idle keeps the
live agents in that state.

Each entry shows the readable name it registered with: the repository or
work-tree base, and, when other live agents share it, a short suffix of the
id that tells them apart. A name is exact enough to send to when it names one
live agent. The cwd is the session-start snapshot. A local text listing
writes $HOME as ~; a remote listing and --json keep it absolute.

An entry started in Rex records its Rex block and its session, from REX_SESSION
or looked up from the block. A live entry's label is resolved when listing,
because a session can be renamed. --rex-session keeps the entries whose Rex
session id or label is NAME.

--machine NAME lists the agents on a configured machine, through the same
transport send uses. That machine's registry decides liveness, names and Rex
labels; each entry's address is recado://NAME/<id>, ready for send.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			if state != "" && !store.AgentState(state).Valid() {
				return usagef("unknown --state %q: want busy or idle", state)
			}
			lister := agents.Lister{Root: a.Root, Machines: a.Machines, Rex: a.rex}
			list, damaged, err := lister.List(machine, all)
			if err != nil {
				return err
			}
			for _, reason := range damaged {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "warning: agent not listed: %v\n", reason); err != nil {
					return err
				}
			}
			matching := make([]agents.Agent, 0, len(list))
			for _, ag := range list {
				if state != "" && ag.State != state {
					continue
				}
				if rexSession != "" && ag.RexSession != rexSession && ag.RexLabel != rexSession {
					continue
				}
				matching = append(matching, ag)
			}
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Agents []agents.Agent `json:"agents"`
				}{matching})
			}
			return printAgents(cmd.OutOrStdout(), matching, machine == "" || machine == addr.LocalMachine)
		}),
	}
	cmd.Flags().BoolVar(&all, "all", false, "also list agents whose session is gone")
	cmd.Flags().StringVar(&state, "state", "", "only live agents in this state: busy or idle")
	cmd.Flags().StringVar(&machine, "machine", "", "list this machine's agents (default: local)")
	cmd.Flags().StringVar(&rexSession, "rex-session", "", "only agents in this Rex session (id or label)")
	return cmd
}

func printAgents(w io.Writer, list []agents.Agent, local bool) error {
	if len(list) == 0 {
		return nil
	}
	tw := newTable(w, "ID", "NAME", "HARNESS", "PID", "SESSION", "STATE", "REX", "CWD")
	for _, ag := range list {
		cwd := ag.CWD
		if local && cwd != "" {
			cwd = shortenHome(cwd)
		}
		session := "gone"
		if ag.Live {
			session = "live"
		}
		tw.row(ag.ID, ag.Name, ag.Harness, strconv.Itoa(ag.PID), session, ag.State, ag.RexLabel, cwd)
	}
	return tw.Flush()
}

type table struct{ *tabwriter.Writer }

func newTable(w io.Writer, header ...string) table {
	t := table{tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)}
	t.row(header...)
	return t
}

func (t table) row(cells ...string) {
	for i, c := range cells {
		if c == "" {
			cells[i] = "-"
		}
	}
	fmt.Fprintln(t, strings.Join(cells, "\t"))
}

func (a *app) newWhoamiCmd() *cobra.Command {
	var upstream bool
	cmd := &cobra.Command{
		Use:   "whoami",
		Short: "Print the caller's address",
		Long: `Print the caller's address.

--upstream prints the address an agent on a remote machine replies to, the
caller's address on this installation's permanent id. Use it instead of
building one from the hostname.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			self, err := a.whoami()
			if err != nil {
				return err
			}
			if !upstream && !jsonFlag(cmd) {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), self.String())
				return err
			}
			up, err := a.upstreamAddress(self)
			if err != nil {
				return err
			}
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), struct {
					Address  string `json:"address"`
					Agent    string `json:"agent"`
					Upstream string `json:"upstream"`
				}{self.String(), self.Agent, up.String()})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), up.String())
			return err
		}),
	}
	cmd.Flags().BoolVar(&upstream, "upstream", false, "print the address remote agents reply to")
	return cmd
}

// upstreamAddress is how remote machines address self: this installation's
// permanent id as the Upstream machine.
func (a *app) upstreamAddress(self addr.Address) (addr.Address, error) {
	if !self.IsLocal() {
		return addr.Address{}, usagef("%s is not an agent on this machine", self)
	}
	r, err := a.machineRegistry()
	if err != nil {
		return addr.Address{}, err
	}
	id, err := r.SelfID()
	if err != nil {
		return addr.Address{}, fmt.Errorf("installation id: %w", err)
	}
	return addr.Address{Machine: id, Agent: self.Agent, Upstream: true}, nil
}

func shortenHome(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return path
}
