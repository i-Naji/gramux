package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/i-Naji/gramux/internal/engine"
)

// A grant's chat lists may name a Telegram folder, "folder:Work", which
// stands for the chats in that folder now: the folder is read again at most
// every folderTTL, so a chat moved in or out counts within a minute. A
// folder that cannot be read, or is not there, stands for no chat.

const folderPrefix = "folder:"

// folderTTL is how long a folder's chats are taken as known.
const folderTTL = time.Minute

// folderGrace is how long what a folder stood for counts while it cannot be read
// again. What the owner changed in it meanwhile is not known.
const folderGrace = 5 * time.Minute

// IsFolder reports whether a list entry names a folder by its title.
func IsFolder(c string) bool {
	name, ok := strings.CutPrefix(c, folderPrefix)
	return ok && strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= 64 && !strings.ContainsAny(name, ",\r\n\t")
}

// folderMembers is what a folder stood for when it was last read.
type folderMembers struct {
	chats   []string
	at      time.Time
	problem string
}

// Folders are the folders on the grant's chat lists, in lower case.
func (g Grant) Folders() []string {
	var out []string
	for _, c := range append(append(slices.Clone(g.ReadChats), g.SendTo...), g.ApproveChats...) {
		if IsFolder(c) && !slices.Contains(out, aliasKeyOf(c)) {
			out = append(out, aliasKeyOf(c))
		}
	}
	return out
}

// ResolveFolders reads again the folders on the grant's lists that are not
// fresh for the account. The transport calls it before a call, like
// ResolveChat for aliases.
func (s *Service) ResolveFolders(ctx context.Context, g Grant, account string) {
	a := engine.Account{Tenant: g.Tenant, User: account}
	names := g.Folders()
	if len(names) == 0 || !g.account(account) || !s.Accounts[a] {
		return
	}
	now := s.now()
	var stale []string
	for _, name := range names {
		if v, ok := s.folders.Load(aliasKey{a, name}); !ok || now.Sub(v.(folderMembers).at) >= folderTTL {
			stale = append(stale, name)
		}
	}
	if len(stale) == 0 {
		return
	}
	store := func(name string, m folderMembers) {
		m.at = now
		s.folders.Store(aliasKey{a, name}, m)
	}
	reader, ok := s.Chats.(engine.Folders)
	if !ok || s.Bots[a] {
		for _, name := range stale {
			store(name, folderMembers{problem: "this account has no folders"})
		}
		return
	}
	list, err := reader.Folders(ctx, a)
	if err != nil {
		for _, name := range stale {
			// Keep what it stood for; read it again on the next call.
			old, _ := s.folders.Load(aliasKey{a, name})
			prev, _ := old.(folderMembers)
			prev.problem = "the folders could not be read: " + Code(err)
			s.folders.Store(aliasKey{a, name}, prev)
		}
		return
	}
	for _, name := range stale {
		title := strings.TrimPrefix(name, folderPrefix)
		i := slices.IndexFunc(list, func(f engine.Folder) bool { return folderTitle(f.Title) == folderTitle(title) })
		if i < 0 {
			var titles []string
			for _, f := range list {
				titles = append(titles, f.Title)
			}
			store(name, folderMembers{problem: "the account has no folder titled " + title + "; its folders are: " + strings.Join(titles, ", ")})
			continue
		}
		chats, problem := s.expandFolder(ctx, a, list[i], now)
		store(name, folderMembers{chats: chats, problem: problem})
	}
}

// expandFolder lists a folder's chats: those it names, and those of the
// kinds it takes in, less its exclusions.
func (s *Service) expandFolder(ctx context.Context, a engine.Account, f engine.Folder, now time.Time) ([]string, string) {
	out := []string{}
	for _, c := range f.Include {
		if !slices.Contains(f.Exclude, c) && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if !f.ByKind() {
		return out, ""
	}
	problem := ""
	people := f.Contacts && f.NonContacts
	if f.Contacts != f.NonContacts {
		// Whether a person is a contact is not in the chat list: those
		// chats are left out rather than guessed.
		problem = fmt.Sprintf("folder %s takes in people by whether they are contacts, which Gramux cannot tell; only the people it names count", f.Title)
	}
	page, err := s.Chats.Chats(ctx, a, engine.ChatQuery{Archived: !f.ExcludeArchived})
	if err != nil {
		return out, "the chat list could not be read: " + Code(err)
	}
	if page.Partial {
		problem = strings.TrimPrefix(problem+"; only the newest chats were looked at", "; ")
	}
	for _, ch := range page.Chats {
		kindIn := ch.Kind == "user" && people || ch.Kind == "bot" && f.Bots ||
			(ch.Kind == "group" || ch.Kind == "supergroup") && f.Groups || ch.Kind == "channel" && f.Channels
		switch {
		case !kindIn, slices.Contains(f.Exclude, ch.ID), slices.Contains(out, ch.ID):
		case f.ExcludeMuted && ch.MutedUntil.After(now):
		case f.ExcludeRead && ch.Unread == 0 && !ch.MarkedUnread:
		case f.ExcludeArchived && ch.Archived:
		default:
			out = append(out, ch.ID)
		}
	}
	return out, problem
}

// now is the service's time.
func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// foldersInUse are the titles of the folders that any access goes by on an
// account, as they are compared: who can change one of them decides what those
// accesses may do.
func (s *Service) foldersInUse(g Grant, a engine.Account) map[string]bool {
	grants := []Grant{g}
	if s.Accesses != nil {
		grants = append(grants, s.Accesses()...)
	}
	titles := map[string]bool{}
	for _, g := range grants {
		if g.Tenant == a.Tenant && g.account(a.User) {
			for _, name := range g.Folders() {
				titles[folderTitle(strings.TrimPrefix(name, folderPrefix))] = true
			}
		}
	}
	return titles
}

// folderTitle is a title as it is compared.
func folderTitle(title string) string { return strings.ToLower(strings.TrimSpace(title)) }

// checkFolder refuses a change to a folder that an access goes by, and one that
// gives a folder such a title.
func (s *Service) checkFolder(ctx context.Context, g Grant, a engine.Account, op engine.AdminOp) error {
	inUse := s.foldersInUse(g, a)
	if len(inUse) == 0 {
		return nil
	}
	if inUse[folderTitle(op.Title)] {
		return errFolder
	}
	if op.Op == "folder_create" {
		return nil
	}
	reader, ok := s.Chats.(engine.Folders)
	if !ok {
		return ErrUnsupported
	}
	list, err := reader.Folders(ctx, a)
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return err
	}
	i := slices.IndexFunc(list, func(f engine.Folder) bool { return f.ID == op.FolderID })
	if i < 0 {
		return fmt.Errorf("%w: the account has no folder %d", engine.ErrNotFound, op.FolderID)
	}
	if inUse[folderTitle(list[i].Title)] {
		return errFolder
	}
	return nil
}

// checkKinds refuses a step that moves chats into or out of a folder that an
// access goes by: one that takes in chats by kind, and leaves out those that by
// tells, such as the muted ones.
func (s *Service) checkKinds(ctx context.Context, g Grant, a engine.Account, by func(engine.Folder) bool) error {
	inUse := s.foldersInUse(g, a)
	reader, ok := s.Chats.(engine.Folders)
	if len(inUse) == 0 || !ok {
		return nil
	}
	list, err := reader.Folders(ctx, a)
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return err
	}
	for _, f := range list {
		if f.ByKind() && by(f) && inUse[folderTitle(f.Title)] {
			return errFolder
		}
	}
	return nil
}

var errFolder = fmt.Errorf("%w: an access goes by that folder", ErrForbidden)

// folderChats is what a folder on the grant's lists stands for now.
func (s *Service) folderChats(a engine.Account, entry string) (folderMembers, bool) {
	v, ok := s.folders.Load(aliasKey{a, aliasKeyOf(entry)})
	if !ok {
		return folderMembers{}, false
	}
	m := v.(folderMembers)
	if s.now().Sub(m.at) > folderGrace {
		m.chats = nil
		if m.problem == "" {
			m.problem = "the folder was not read for some time"
		}
	}
	return m, true
}
