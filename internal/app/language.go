package app

import (
	"context"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// maxTranslated is how many messages one call translates.
const maxTranslated = 20

// LinkQuery is a link to look at.
type LinkQuery struct {
	URL string `json:"url"`
}

// shared is the range carriers and overlay networks use inside (RFC 6598).
var shared = netip.MustParsePrefix("100.64.0.0/10")

// publicURL checks that a link leads to a public web page. Telegram fetches
// it, not this machine; but a link into a private network tells Telegram
// about that network and can show nothing.
func publicURL(raw string) error {
	if len(raw) == 0 || len(raw) > 2048 {
		return bad("url", "is a link of at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return bad("url", "starts with http:// or https:// and names a site")
	}
	if u.User != nil {
		return bad("url", "must not carry a name or password")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip = ip.Unmap(); !ip.IsGlobalUnicast() || ip.IsPrivate() || shared.Contains(ip) {
			return bad("url", "leads into a private network")
		}
		return nil
	}
	i := strings.LastIndexByte(host, '.')
	if i < 0 {
		return bad("url", "leads into a private network")
	}
	switch host[i+1:] {
	case "local", "localhost", "internal", "lan", "home", "arpa", "test", "invalid":
		return bad("url", "leads into a private network")
	}
	return nil
}

// LinkPreview returns what Telegram shows under a link. Telegram's servers
// fetch the page, so the link leaves this machine: it takes the send scope.
func (s *Service) LinkPreview(ctx context.Context, g policy.Grant, account string, q LinkQuery) (p engine.LinkPreview, err error) {
	c, err := s.enter("link preview", g, account, "")
	defer func() { c.done(err, "none", p.None) }()
	if err != nil {
		return engine.LinkPreview{}, err
	}
	if err := publicURL(q.URL); err != nil {
		return engine.LinkPreview{}, err
	}
	return s.Chats.LinkPreview(ctx, c.a, q.URL)
}

// TranslateRequest names messages and the language to read them in, such as
// "en".
type TranslateRequest struct {
	MessageIDs []int  `json:"message_ids"`
	To         string `json:"to"`
}

// Translated is messages in another language.
type Translated struct {
	Chat     string            `json:"chat"`
	To       string            `json:"to"`
	Messages []TranslatedInOne `json:"messages"`
}

// TranslatedInOne is one message of it.
type TranslatedInOne struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

var language = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z]{2,4})?$`)

// Translate translates messages of a chat of the read list, on Telegram's
// servers. Telegram may keep it for Premium accounts.
func (s *Service) Translate(ctx context.Context, g policy.Grant, account, chat string, in TranslateRequest) (res Translated, err error) {
	c, err := s.enter("translate", g, account, chat)
	defer func() { c.done(err, "chat", chat, "to", in.To, "messages", len(res.Messages)) }()
	if err != nil {
		return Translated{}, err
	}
	if len(in.MessageIDs) > maxTranslated {
		return Translated{}, bad("message_ids", "lists 1 to %d messages", maxTranslated)
	}
	if err := messageIDs(in.MessageIDs); err != nil {
		return Translated{}, err
	}
	if !language.MatchString(in.To) {
		return Translated{}, bad("to", "is a language code such as en or pt-BR")
	}
	texts, err := s.Chats.Translate(ctx, c.a, chat, in.MessageIDs, in.To)
	if err != nil {
		return Translated{}, err
	}
	res = Translated{Chat: chat, To: in.To, Messages: []TranslatedInOne{}}
	for i, text := range texts[:min(len(texts), len(in.MessageIDs))] {
		res.Messages = append(res.Messages, TranslatedInOne{ID: in.MessageIDs[i], Text: text})
	}
	return res, nil
}
