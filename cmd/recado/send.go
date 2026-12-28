package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/remote"
)

func (a *app) newSendCmd() *cobra.Command {
	meta := metaFlag{}
	kind := envelope.KindMessage
	var files []string
	cmd := &cobra.Command{
		Use:   "send TO TEXT",
		Short: "Send a message to another agent",
		Long: `Send a message to another agent and return: recado owns delivery from then on.

TEXT may be "-" to read the body from stdin. TO is an agent id (or a unique
prefix or suffix of one), or the name "recado agents" shows for it. A bare TO
means this machine; recado://<machine>/<id> reaches a pinned machine directly
and goes through its configured route otherwise.

Use --file PATH (repeatable) to attach files. The recipient sees an attached:
<path> line for each; paths written in TEXT are not attached. Up to 5 MB total
per message. Attachments to a Peer or an Upstream address travel inside the
envelope.`,
		Args: cobra.ExactArgs(2),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			body, err := readBody(cmd, args[1])
			if err != nil {
				return err
			}
			return a.send(cmd, args[0], kind, body, meta, files)
		}),
	}
	cmd.Flags().StringVar(&kind, "kind", envelope.KindMessage, "message kind: message, question, answer, complete, followup, ...")
	cmd.Flags().Var(meta, "meta", "metadata pair k=v (repeatable)")
	cmd.Flags().StringArrayVar(&files, "file", nil, "attach a file (repeatable)")
	return cmd
}

func (a *app) newAskCmd() *cobra.Command {
	meta := metaFlag{}
	var files []string
	cmd := &cobra.Command{
		Use:   "ask TO QUESTION",
		Short: "Ask another agent a question",
		Long: `Ask another agent a question as kind "question" and return.

It does not block: end your turn and the answer arrives as your next turn, or,
on a busy Pi, inside the running turn.

A pinned machine is reached directly.

Use --file PATH (repeatable) to attach files. The recipient sees an attached:
<path> line for each; paths written in QUESTION are not attached. Up to 5 MB
total per message. Attachments to a Peer or an Upstream address travel inside
the envelope.`,
		Args: cobra.ExactArgs(2),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			body, err := readBody(cmd, args[1])
			if err != nil {
				return err
			}
			return a.send(cmd, args[0], envelope.KindQuestion, body, meta, files)
		}),
	}
	cmd.Flags().Var(meta, "meta", "metadata pair k=v (repeatable)")
	cmd.Flags().StringArrayVar(&files, "file", nil, "attach a file (repeatable)")
	return cmd
}

func (a *app) newReplyCmd() *cobra.Command {
	var files []string
	cmd := &cobra.Command{
		Use:   "reply ID TEXT",
		Short: "Answer a message you received",
		Long: `Answer message ID as kind "answer".

The answer goes to that message's sender, carries its id in reply_to, and
copies its meta. Always name the message: never "the last question".

If the message came from a pinned machine, the answer goes there directly.

Use --file PATH (repeatable) to attach files; the recipient sees an attached:
<path> line for each, up to 5 MB total. Paths written in TEXT are not attached.
Attachments to a message from a Peer or an Upstream address travel inside the
envelope.`,
		Args: cobra.ExactArgs(2),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			body, err := readBody(cmd, args[1])
			if err != nil {
				return err
			}
			attachments, err := messageAttachments(files)
			if err != nil {
				return err
			}
			from, err := a.whoami()
			if err != nil {
				return err
			}
			r, err := a.relayWithWarn(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			res, err := r.Reply(from, args[0], body, attachments...)
			return printDelivered(cmd, res, err)
		}),
	}
	cmd.Flags().StringArrayVar(&files, "file", nil, "attach a file (repeatable)")
	return cmd
}

func (a *app) send(cmd *cobra.Command, toArg, kind, body string, meta map[string]string, files []string) error {
	to, err := addr.Parse(toArg)
	if err != nil {
		return usage(err)
	}
	attachments, err := messageAttachments(files)
	if err != nil {
		return err
	}
	from, err := a.whoami()
	if err != nil {
		return err
	}
	r, err := a.relayWithWarn(cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	env, err := envelope.New(from, to, kind, body, meta)
	if err != nil {
		return usage(err)
	}
	env.Attachments = attachments
	res, err := r.Send(env)
	return printDelivered(cmd, res, err)
}

// printDelivered prints what Relay.Send or Relay.Reply returned. A message that
// was delivered is reported as sent even when enrollment then failed: an error
// would invite a retry that stores a second copy.
func printDelivered(cmd *cobra.Command, res deliver.Result, err error) error {
	var enrollment *deliver.EnrollError
	switch {
	case errors.As(err, &enrollment):
		remark(cmd, "warning: %v\n", enrollment)
	case err != nil && res.Message.Envelope.ID == "":
		return err
	case err != nil:
		remark(cmd, "warning: message stored, but %v\n", err)
	}
	if res.Held {
		remark(cmd, "message is held for machine %q: %s\n", res.HeldMachine, res.HeldReason)
	}
	return printSent(cmd, view(res))
}

// remark writes to stderr about a message already delivered, so failing to
// write it changes nothing.
func remark(cmd *cobra.Command, format string, args ...any) {
	// Unless someone listens for it, SIGPIPE from a write to stderr kills the
	// process.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format, args...)
}

func (a *app) newDeliverCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "deliver",
		Short:  "Deliver envelopes read from stdin",
		Hidden: true,
		Long: `Read finished envelopes (one JSON object per line) on stdin and deliver each.

This is the one entry point for remote sends, the relay and other software.`,
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			svc, err := a.service()
			if err != nil {
				return err
			}
			in := bufio.NewReader(cmd.InOrStdin())
			delivered := []remote.Delivered{}
			for {
				line, rerr := in.ReadBytes('\n')
				if len(bytes.TrimSpace(line)) > 0 {
					env, err := envelope.Decode(line)
					if err != nil {
						return usage(err)
					}
					ans := svc.Accept(env, deliver.UnknownMachine, deliver.Route{})
					switch ans.Outcome {
					case deliver.Accepted, deliver.AlreadyHad:
					case deliver.Refused:
						if ans.Refusal == deliver.RefusedAttachment {
							return usage(ans.Err)
						}
						return ans.Err
					case deliver.TryLater:
						if !ans.Stored {
							return ans.Err
						}
						remark(cmd, "warning: message stored, but %v\n", ans.Err)
					default:
						return fmt.Errorf("deliver: unexpected outcome %d", ans.Outcome)
					}
					delivered = append(delivered, view(ans.Result))
				}
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						break
					}
					return rerr
				}
			}
			if jsonFlag(cmd) {
				return printJSON(cmd.OutOrStdout(), remote.DeliverResponse{Delivered: delivered})
			}
			for _, r := range delivered {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), r.Short); err != nil {
					return err
				}
			}
			return nil
		}),
	}
	cmd.Flags().Bool("attachments", false, "accept attachments in envelopes")
	_ = cmd.Flags().MarkHidden("attachments")
	return cmd
}
