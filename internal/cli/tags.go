package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"ircord/cli/internal/adminclient"
	"ircord/cli/internal/contract"
	"ircord/cli/internal/ui"
)

const tagExitCodes = `Exit codes: 0 completed; 2 the ID or name breaks a tag rule, or the list is full;
3 admin authentication rejected; 4 backend unreachable, failed, timed out or without
this command; 5 no owner tag has that ID, or the backend has no IRCord accounts; 6 the
backend refused the change (the ID is already on the list, or the tag is built-in);
130 cancelled.`

// tagOutcome is what a tag command shows above the tag list in text output.
type tagOutcome struct {
	heading string
	rows    [][2]string
}

// tagCommand runs one channel tag request. JSON output is the backend's tag list, as
// it stands after the request; text output adds the outcome above the list.
func tagCommand(cmd *cobra.Command, flags *remoteFlags, getenv func(string) string, printer func() ui.Printer,
	run func(context.Context, *adminclient.Client, []string) (tagOutcome, contract.AdminChannelTags, error)) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		client, err := flags.client(cmd, getenv)
		if err != nil {
			return err
		}
		defer client.Close()
		outcome, tags, err := run(cmd.Context(), client, args)
		if err != nil {
			var exit *exitError
			if errors.As(err, &exit) {
				return err
			}
			return &exitError{changeExitCode(err), err}
		}
		p := printer()
		if p.JSON {
			if err := p.Encode(tags); err != nil {
				return &exitError{1, errors.New("cannot write administration output")}
			}
			return nil
		}
		if outcome.heading != "" {
			p.Heading(outcome.heading)
			for _, row := range outcome.rows {
				p.Row(row[0], row[1])
			}
		}
		renderTags(p, tags)
		fmt.Fprintln(p.Out)
		return nil
	}
	return cmd
}

func renderTags(p ui.Printer, v contract.AdminChannelTags) {
	owner := 0
	for _, tag := range v.Tags {
		if !tag.BuiltIn {
			owner++
		}
	}
	p.Heading(fmt.Sprintf("Channel tags · %d of %d owner tags", owner, v.MaxOwnerTags))
	for _, tag := range v.Tags {
		name := "Built-in"
		if !tag.BuiltIn {
			name = "(no name)"
			if tag.Name != nil && *tag.Name != "" {
				name = *tag.Name
			}
		}
		p.Row(ui.Plain(tag.Id), name+" · "+channelCount(tag.Channels))
	}
}

func channelCount(n int64) string {
	if n == 1 {
		return "1 channel"
	}
	return strconv.FormatInt(n, 10) + " channels"
}

// changeSent explains a timeout of a request that changes the tag list. Only such a
// request can still finish on the backend; a timed-out read changed nothing.
func changeSent(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("tag change timed out; the backend may still finish it, so run 'ircordctl tags list' to check: %w", err)
	}
	return err
}

// tagInput refuses, before any request, an ID that can't name a tag in a request path
// and an empty name. The backend checks every other rule, so the CLI never disagrees
// with Administration in the web app.
func tagInput(id string, name *string) error {
	if err := adminclient.CheckPathSegment("tag ID", id); err != nil {
		return &exitError{2, err}
	}
	if name != nil && strings.TrimSpace(*name) == "" {
		return &exitError{2, errors.New("the tag name is empty")}
	}
	return nil
}

func tagCommands(flags *remoteFlags, getenv func(string) string, printer func() ui.Printer) *cobra.Command {
	root := &cobra.Command{Use: "tags", Short: "Manage channel tags", GroupID: "admin",
		Long: `Manage the server's channel tags. Channel operators choose tags for their channels
from this list. The built-in news and gallery tags can't be changed. Owner tags only
filter channels; they have no view of their own.`}
	list := tagCommand(&cobra.Command{Use: "list", Short: "List channel tags and how many channels carry each", Args: cobra.NoArgs,
		Long:    "List the built-in tags, then the owner tags in the order they were added. Each tag shows how many channels carry it.\n\n" + tagExitCodes,
		Example: "ircordctl tags list\nircordctl tags list --json"}, flags, getenv, printer,
		func(ctx context.Context, c *adminclient.Client, _ []string) (tagOutcome, contract.AdminChannelTags, error) {
			tags, err := c.ChannelTags(ctx)
			return tagOutcome{}, tags, err
		})
	add := tagCommand(&cobra.Command{Use: "add <id> <name>", Short: "Add an owner tag", Args: cobra.ExactArgs(2),
		Long: `Add an owner tag. The ID is 1 to 24 lowercase letters, digits and hyphens, and
starts with a letter or digit. The IDs nsfw, sfw, all and none, and IDs that start with
nsfw-, are reserved. The ID can't change later. The name is what people see: 1 to 32
visible characters, unique among owner tags with case ignored.

` + tagExitCodes,
		Example: "ircordctl tags add food Food\nircordctl tags add game-night 'Game night'"}, flags, getenv, printer,
		func(ctx context.Context, c *adminclient.Client, args []string) (tagOutcome, contract.AdminChannelTags, error) {
			id, name := args[0], args[1]
			if err := tagInput(id, &name); err != nil {
				return tagOutcome{}, contract.AdminChannelTags{}, err
			}
			tags, err := c.AddChannelTag(ctx, id, name)
			return tagOutcome{heading: "Tag added · " + ui.Plain(id)}, tags, changeSent(err)
		})
	rename := tagCommand(&cobra.Command{Use: "rename <id> <name>", Short: "Give an owner tag a new name", Args: cobra.ExactArgs(2),
		Long: `Give an owner tag a new name. The ID stays the same, so each channel keeps the tag.
Built-in tags can't be renamed.

` + tagExitCodes,
		Example: "ircordctl tags rename food Cooking"}, flags, getenv, printer,
		func(ctx context.Context, c *adminclient.Client, args []string) (tagOutcome, contract.AdminChannelTags, error) {
			id, name := args[0], args[1]
			if err := tagInput(id, &name); err != nil {
				return tagOutcome{}, contract.AdminChannelTags{}, err
			}
			tags, err := c.RenameChannelTag(ctx, id, name)
			return tagOutcome{heading: "Tag renamed · " + ui.Plain(id)}, tags, changeSent(err)
		})
	remove := tagCommand(&cobra.Command{Use: "remove <id>", Short: "Remove an owner tag from the list and from every channel", Args: cobra.ExactArgs(1),
		Long: `Remove an owner tag. The backend takes it off the list and off every channel that
carries it, and sends members the changed channel settings. Saved view filters drop it
when they are next read. Built-in tags can't be removed. Removing an ID that is not on
the list leaves the list as it is. If a removal failed partway, run it again to finish
updating the channels.

` + tagExitCodes,
		Example: "ircordctl tags remove food\nircordctl tags remove food --json"}, flags, getenv, printer,
		func(ctx context.Context, c *adminclient.Client, args []string) (tagOutcome, contract.AdminChannelTags, error) {
			id := args[0]
			if err := tagInput(id, nil); err != nil {
				return tagOutcome{}, contract.AdminChannelTags{}, err
			}
			// Read the list first to report how many channels lose the tag. A failed read
			// stops here, before anything is changed.
			before, err := c.ChannelTags(ctx)
			if err != nil {
				return tagOutcome{}, contract.AdminChannelTags{}, err
			}
			tags, err := c.RemoveChannelTag(ctx, id)
			// A successful removal leaves no channel with the tag, including channels that
			// an earlier removal didn't finish updating.
			outcome := tagOutcome{heading: "Tag not on the list · " + ui.Plain(id), rows: [][2]string{{"Channels", "none carry it now"}}}
			for _, tag := range before.Tags {
				if tag.Id == id && !tag.BuiltIn {
					outcome = tagOutcome{heading: "Tag removed · " + ui.Plain(id), rows: [][2]string{{"Removed from", channelCount(tag.Channels)}}}
				}
			}
			return outcome, tags, changeSent(err)
		})
	root.AddCommand(list, add, rename, remove)
	return root
}
