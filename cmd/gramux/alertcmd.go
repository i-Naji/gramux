package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
)

// alertCmd lists, adds and removes the owner's alert rules.
func (c *cli) alertCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("alert needs list, add or remove; run gramux help alert")
	}
	switch args[0] {
	case "list":
		fs := c.flags("alert list", c.out)
		path := fs.String("config", "", "configuration file")
		if done, err := parse(fs, args[1:]); done {
			return err
		}
		cfg, _, err := c.loadConfig(*path)
		if err != nil {
			return err
		}
		if len(cfg.Alerts) == 0 {
			fmt.Fprintln(c.out, "No alerts. Add one with gramux alert add.")
		}
		for _, a := range cfg.Alerts {
			fmt.Fprintf(c.out, "%s: %s\n", a.Name, describeAlert(a))
		}
		return nil
	case "add":
		return c.alertAdd(args[1:])
	case "remove":
		fs := c.flags("alert remove", c.out)
		path := fs.String("config", "", "configuration file")
		name, done, err := parseWithName(fs, args[1:], "the NAME of the alert")
		if done {
			return err
		}
		return c.changeAlerts(*path, name, nil, false)
	}
	return fmt.Errorf("alert %s: unknown; run gramux help alert", args[0])
}

func (c *cli) alertAdd(args []string) error {
	fs := c.flags("alert add", c.out)
	path := fs.String("config", "", "configuration file")
	account := fs.String("account", "", "the account to watch")
	chats := fs.String("chats", "", `chats to watch, by id, or "*" for every chat`)
	from := fs.String("from", "", "people whose messages are pushed, such as user:123")
	keywords := fs.String("keywords", "", "words whose messages are pushed, comma separated")
	mentions := fs.Bool("mentions", false, "push messages that mention you")
	replace := fs.Bool("replace", false, "replace an alert of the same name")
	name, done, err := parseWithName(fs, args, "the NAME of the alert")
	if done {
		return err
	}
	a := config.Alert{Name: name, Account: *account, Chats: access.SplitList(*chats), From: access.SplitList(*from), Mentions: *mentions}
	for _, k := range strings.Split(*keywords, ",") {
		if k = strings.TrimSpace(k); k != "" {
			a.Keywords = append(a.Keywords, k)
		}
	}
	return c.changeAlerts(*path, name, &a, *replace)
}

// changeAlerts puts an alert in the configuration, or takes one out when a
// is nil.
func (c *cli) changeAlerts(path, name string, a *config.Alert, replace bool) error {
	file, err := c.configPath(path)
	if err != nil {
		return err
	}
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	list, err := doc.Root().Objects("alerts")
	if err != nil {
		return err
	}
	var kept []*configfile.Object
	found := false
	for _, o := range list {
		var n string
		_ = o.Get("name", &n)
		if n == name {
			found = true
			continue
		}
		kept = append(kept, o)
	}
	switch {
	case a == nil && !found:
		return fmt.Errorf("there is no alert called %s", name)
	case a != nil && found && !replace:
		return fmt.Errorf("alert %s exists; pass --replace to change it", name)
	}
	if a != nil {
		o, err := configfile.FromValue(a)
		if err != nil {
			return err
		}
		kept = append(kept, o)
	}
	if len(kept) == 0 {
		doc.Root().Delete("alerts")
	} else if err := doc.Root().SetObjects("alerts", kept); err != nil {
		return err
	}
	if _, err := doc.Check(); err != nil {
		return err
	}
	ch := &configfile.Change{Doc: doc, Now: c.now}
	if _, err := ch.Commit(); err != nil {
		return err
	}
	if a == nil {
		fmt.Fprintf(c.out, "Removed alert %s.\n", name)
	} else {
		fmt.Fprintf(c.out, "Alert %s: %s.\n", name, describeAlert(*a))
	}
	c.restartNote(doc.Path, doc.Listen())
	return nil
}

func describeAlert(a config.Alert) string {
	where := "every chat"
	if !(len(a.Chats) == 1 && a.Chats[0] == "*") {
		where = strings.Join(a.Chats, ", ")
	}
	var why []string
	if len(a.From) > 0 {
		why = append(why, "from "+strings.Join(a.From, ", "))
	}
	if len(a.Keywords) > 0 {
		why = append(why, "with "+strings.Join(a.Keywords, ", "))
	}
	if a.Mentions {
		why = append(why, "mentioning you")
	}
	if len(why) == 0 {
		why = []string{"every new message"}
	}
	return fmt.Sprintf("on %s, in %s: %s", a.Account, where, strings.Join(why, " or "))
}
