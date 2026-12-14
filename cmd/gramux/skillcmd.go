package main

import (
	"errors"
	"fmt"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/skill"
	"github.com/i-Naji/gramux/internal/version"
)

func (c *cli) skillCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("skill needs install or uninstall; run gramux help skill")
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(c.out, help["skill"])
		return nil
	}
	if args[0] != "install" && args[0] != "uninstall" {
		return fmt.Errorf("skill %s: unknown; use install or uninstall", args[0])
	}
	fs := c.flags("skill "+args[0], c.out)
	ids := fs.String("client", "", "codex, claude, or both: their user skills directories")
	dir := fs.String("dir", "", "a skills directory; the skill goes in DIR/telegram")
	force := fs.Bool("force", false, "also replace or remove files edited since installation")
	if done, err := parse(fs, args[1:]); done {
		return err
	}
	targets, err := c.skillTargets(*ids, *dir)
	if err != nil {
		return err
	}
	failed := false
	for _, t := range targets {
		var rep skill.Report
		if args[0] == "install" {
			rep, err = skill.Install(gramux.Skill(), t, version.Version, *force)
		} else {
			rep, err = skill.Uninstall(t, *force)
		}
		if err != nil {
			fmt.Fprintf(c.out, "%s: %v\n", t, err)
			failed = true
			continue
		}
		fmt.Fprintf(c.out, "%s %s:\n%s", args[0], rep.Dir, rep)
		if len(rep.Kept) > 0 {
			fmt.Fprintln(c.out, "  Edited files were kept; pass --force to replace or remove them.")
		}
	}
	if failed {
		return errQuiet
	}
	return nil
}

func (c *cli) skillTargets(ids, dir string) ([]string, error) {
	var out []string
	if dir != "" {
		d, err := absPath(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	known := skill.Targets(c.home())
	for _, id := range access.SplitList(ids) {
		d, ok := known[id]
		if !ok {
			return nil, fmt.Errorf("--client %s: skills install for codex or claude; use --dir for others", id)
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil, errors.New("choose where: --client codex,claude or --dir DIR")
	}
	return out, nil
}
