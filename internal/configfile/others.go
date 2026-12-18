package configfile

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/config"
)

// Found is a configuration file and how many accounts it has.
type Found struct {
	Path     string
	Accounts int
}

// Others lists the Gramux configurations in path's folder other than path:
// .json files that load as one. Backups end in a date, not .json, so they are
// not among them. When the default file is missing, one of these is usually
// the configuration, made or renamed under another name.
func Others(path string) []Found {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Found
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(dir, name)
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") || p == path {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		cfg, err := config.Parse(raw, p)
		if err != nil {
			continue
		}
		out = append(out, Found{Path: p, Accounts: len(cfg.AccountList)})
	}
	slices.SortFunc(out, func(a, b Found) int { return strings.Compare(a.Path, b.Path) })
	return out
}
