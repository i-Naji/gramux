package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/policy"
)

// parseMixed parses flags and arguments in any order.
func parseMixed(fs *flag.FlagSet, args []string) (words []string, done bool, err error) {
	for {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil, true, nil
		} else if err != nil {
			return nil, true, err
		}
		if fs.NArg() == 0 {
			return words, false, nil
		}
		words, args = append(words, fs.Arg(0)), fs.Args()[1:]
	}
}

// usageOf is how each command that changes a list is written.
var usageOf = map[string]string{
	"allow":   "gramux access allow NAME read|send CHAT...|all, or allow NAME files",
	"remove":  "gramux access remove NAME read|send CHAT...|all, or remove NAME files",
	"block":   "gramux access block NAME [read|send] CHAT...",
	"unblock": "gramux access unblock NAME [read|send] CHAT...",
}

// changeOf reads what follows the name in allow, remove, block and unblock.
func changeOf(verb string, words []string) (access.Change, error) {
	var ch access.Change
	usage := errors.New("write it as: " + usageOf[verb])
	blocks := verb == "block" || verb == "unblock"
	if len(words) == 0 {
		return ch, usage
	}
	on := words[0]
	switch {
	case on == "files" && !blocks:
		if len(words) > 1 {
			return ch, fmt.Errorf("files are downloaded from the chats it reads, so no chat goes with them; %w", usage)
		}
		ch.Files, ch.RemoveFiles = verb == "allow", verb == "remove"
		return ch, nil
	case on == "read" || on == "send":
		words = words[1:]
	case blocks:
		on = "" // both
	default:
		return ch, fmt.Errorf("say read or send; %w", usage)
	}
	var chats []string
	for _, w := range words {
		for _, c := range strings.Split(w, ",") { // a folder's title can have spaces
			c = strings.TrimSpace(c)
			switch {
			case c == "":
				continue
			case c == "all" && blocks:
				return ch, errors.New("a block names chats; to take every chat away: gramux access remove NAME read|send all")
			case c == "all":
				c = policy.Every
			case c == policy.Every:
				return ch, errors.New("for every chat write all, not *")
			case c == "read" || c == "send" || c == "files":
				return ch, fmt.Errorf("one of read, send and files at a time; %w", usage)
			}
			chats = append(chats, c)
		}
	}
	if len(chats) == 0 {
		return ch, usage
	}
	var l access.Lists
	if on != "send" {
		l.Read = chats
	}
	if on != "read" {
		l.Send = chats
	}
	*map[string]*access.Lists{"allow": &ch.Allow, "remove": &ch.Remove, "block": &ch.Block, "unblock": &ch.Unblock}[verb] = l
	return ch, nil
}

// accessChange adds to an existing access, or takes from it, and keeps the
// rest of it as it is, unlike add --replace-access, which sets all of it.
func (c *cli) accessChange(ctx context.Context, verb string, args []string) error {
	return c.editAccess(ctx, verb, args, func(words []string, before config.Token) (config.Token, []string, error) {
		change, err := changeOf(verb, words)
		if err != nil {
			return before, nil, err
		}
		after, err := change.Apply(before)
		if err != nil {
			return before, nil, err
		}
		return after, notes(change, before, after), nil
	})
}

// notes say what the lists after a change do not make plain.
func notes(ch access.Change, before, after config.Token) []string {
	var out []string
	say := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	names := func(chats []string) string {
		return strings.ReplaceAll(strings.Join(chats, ", "), policy.Every, "all")
	}
	for _, l := range []struct {
		do                                           string
		allow, remove, block, unblock                []string
		listBefore, blocksBefore, listNow, blocksNow []string
	}{
		{"read", ch.Allow.Read, ch.Remove.Read, ch.Block.Read, ch.Unblock.Read, before.ReadChats, before.ReadBlocks, after.ReadChats, after.ReadBlocks},
		{"send", ch.Allow.Send, ch.Remove.Send, ch.Block.Send, ch.Unblock.Send, before.SendTo, before.SendBlocks, after.SendTo, after.SendBlocks},
	} {
		if open := access.Open(l.remove, l.listNow, l.blocksNow); len(open) > 0 {
			say("It may still %s %s through %s. To keep it out: gramux access block %s %s %s",
				l.do, names(open), names(wide(l.listNow)), after.Name, l.do, strings.Join(open, " "))
		} else if missing := access.Missing(l.remove, l.listBefore); len(missing) > 0 {
			say("Not on its %s list: %s. If a name there, such as @name, is the same chat, remove that name.", l.do, names(missing))
		}
		if slices.Contains(l.remove, policy.Every) && len(l.listNow) > 0 {
			say("It may still %s what you named: %s.", l.do, names(l.listNow))
		}
		if missing := access.Missing(l.unblock, l.blocksBefore); len(missing) > 0 {
			say("Not blocked to %s: %s.", l.do, names(missing))
		}
		for _, chat := range l.unblock {
			if len(access.Missing([]string{chat}, l.blocksBefore)) > 0 {
				continue
			}
			if len(access.Missing([]string{chat}, l.listNow)) == 0 || len(access.Open([]string{chat}, l.listNow, nil)) > 0 {
				say("It may %s %s again.", l.do, chat)
			} else {
				say("Nothing else lets it %s %s. To allow it: gramux access allow %s %s %s", l.do, chat, after.Name, l.do, chat)
			}
		}
		if len(l.allow)+len(l.block) > 0 && mixed(l.listNow, l.blocksNow) {
			say("If an ID and a @name are the same chat and one of them is blocked, the chat is blocked.")
		}
	}
	return slices.Compact(out)
}

// wide are the entries that stand for many chats.
func wide(list []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(c string) bool { return c != policy.Every && !policy.IsFolder(c) })
}

// mixed reports whether one chat can be on both lists in two ways of writing.
func mixed(list, blocks []string) bool {
	name := func(c string) bool { return policy.IsAlias(c) }
	id := func(c string) bool { return c != policy.Every && !policy.IsAlias(c) && !policy.IsFolder(c) }
	return slices.ContainsFunc(list, name) && slices.ContainsFunc(blocks, id) || slices.ContainsFunc(list, id) && slices.ContainsFunc(blocks, name)
}

// accessRenew moves the end of an access and changes nothing else.
func (c *cli) accessRenew(ctx context.Context, args []string) error {
	return c.editAccess(ctx, "renew", args, func(words []string, before config.Token) (config.Token, []string, error) {
		after, err := before, error(nil)
		if len(words) != 1 {
			return after, nil, errors.New("write it as: gramux access renew NAME 30d")
		}
		if access.IsOwner(before) || before.ExpiresAt == "" {
			return after, nil, errors.New("it never ends, so there is nothing to renew")
		}
		now := c.now()
		ends, err := time.Parse(time.RFC3339, before.ExpiresAt)
		if err != nil {
			return after, nil, err
		}
		var say []string
		from := ends
		if !ends.After(now) {
			from, say = now, []string{"It had ended " + ends.Local().Format("2006-01-02 15:04") + ". It works again, with the same token."}
		}
		until, err := expiresAt(words[0], from)
		if err != nil {
			return after, nil, fmt.Errorf("give a span to add, such as 24h or 30d, or a time after %s", from.UTC().Format(time.RFC3339))
		}
		after.ExpiresAt = until.Format(time.RFC3339)
		return after, say, nil
	})
}

// editAccess changes one access in the configuration and has a running service
// take it up. edit is given the words after the name.
func (c *cli) editAccess(ctx context.Context, verb string, args []string, edit func(words []string, before config.Token) (config.Token, []string, error)) error {
	fs := c.flags("access "+verb, c.out)
	path := fs.String("config", "", "configuration file")
	tenant := fs.String("tenant", "", "tenant of the access, when the name is in several")
	dry := fs.Bool("dry-run", false, "show the change and write nothing")
	words, done, err := parseMixed(fs, args)
	if done {
		return err
	}
	if len(words) == 0 {
		return fmt.Errorf("access %s needs the NAME of the access; gramux access list shows them", verb)
	}
	name := words[0]
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	if !doc.Exists {
		return c.missingConfig(file, *path)
	}
	before, found, err := doc.Token(*tenant, name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("there is no access called %s; gramux access list shows them, and gramux access add makes one", name)
	}
	after, say, err := edit(words[1:], before)
	if err != nil {
		return fmt.Errorf("access %s: %w", name, err)
	}
	if err := doc.PutToken(after); err != nil {
		return err
	}
	if _, err := doc.Check(); err != nil {
		return fmt.Errorf("access %s: %w", name, err)
	}
	same := access.Same(before, after)
	if same {
		fmt.Fprintf(c.out, "Access %s: %s\n", name, access.Describe(after))
	} else {
		fmt.Fprintf(c.out, "Access %s\n  before: %s\n  now:    %s\n", name, access.Describe(before), access.Describe(after))
	}
	for _, s := range say {
		fmt.Fprintln(c.out, s)
	}
	if verb == "allow" {
		warnEvery(c.out, before, after)
		if len(after.Approve) > 0 && len(after.ApproveChats) > 0 && len(access.Missing(after.SendTo, before.SendTo)) > 0 {
			fmt.Fprintf(c.out, "Your approval is asked only in %s; what it sends elsewhere does not wait.\n", strings.Join(after.ApproveChats, ", "))
		}
	}
	if *dry {
		fmt.Fprintln(c.out, "Dry run: nothing written.")
		return nil
	}
	tokens, err := doc.Tokens()
	if err != nil {
		return err
	}
	if same {
		// The service may have missed the change that made it so.
		fmt.Fprintln(c.out, "Nothing changes in the configuration.")
	} else {
		ch := &configfile.Change{Doc: doc, Now: c.now}
		res, err := ch.Commit()
		if err != nil {
			return err
		}
		if res.Backup != "" {
			fmt.Fprintf(c.out, "Previous configuration saved as %s.\n", res.Backup)
		}
		if was, now := access.Tools(before.Scopes), access.Tools(after.Scopes); was != now {
			fmt.Fprintf(c.out, "Its tools are now %s (were %s). A client registered with the old selection sees them after: gramux mcp add CLIENT --access %s --replace%s\n",
				now, was, name, diag.ConfigArg(file, c.getenv))
		}
	}
	if !c.takeEffect(ctx, file, doc.Listen(), anyOwner(file, tokens)) {
		return errQuiet // the service still goes by what it had
	}
	return nil
}
