package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// The approval channel is where the owner decides what agents may do: the
// chats with the owner bots and the approval bots, and the cards in Saved
// Messages with the replies to them. Agents can read it. If one could also
// write there, with the account it drives or as the bot, it would decide for
// itself.

// errReserved is the refusal of a write to the approval channel.
var errReserved = fmt.Errorf("%w: %w", policy.ErrForbidden, engine.ErrReserved)

// everyMessage stands for all messages of a chat, for a write that names none
// but touches them. No message has the number 0.
var everyMessage = []int{0}

// reserved refuses a write that touches the approval channel: the chat with one of the service's own bots,
// from either side, or a card in Saved Messages and the replies to it. The gate
// asks it for every write, with the messages it names and the one it answers.
// People and bots are compared by their Telegram id: names, usernames and
// accounts can be several for one.
func (s *Service) reserved(ctx context.Context, a engine.Account, chat string, messages []int, replyTo int) error {
	bots, all, err := s.ownBots(ctx)
	if err != nil {
		return err
	}
	user, private := userID(chat)
	if len(bots) > 0 || !all {
		// A bot that nobody can identify may be any.
		if private && (!all || bots[user]) {
			return errReserved
		}
		if s.Bots[a] {
			self, err := s.telegramID(ctx, a)
			if err != nil {
				return err
			}
			if !all || self == 0 || bots[self] {
				return errReserved
			}
		}
	}
	if s.Approvals == nil || s.Bots[a] {
		return nil
	}
	cards, err := s.savedCards(ctx)
	if err != nil || len(cards) == 0 {
		return err
	}
	self, err := s.telegramID(ctx, a)
	if err != nil {
		return err
	}
	if self == 0 {
		self = user // who it is cannot be told: then this may be its own chat
	}
	waiting := cards[self]
	if len(waiting) == 0 {
		return nil
	}
	own := private && user == self
	for _, r := range waiting {
		// The numbers of messages outside channels are shared by all of an
		// account's chats, so a card keeps its number in each of them.
		if own && replyTo == r.CardMessage || !strings.HasPrefix(chat, "channel:") && slices.Contains(messages, r.CardMessage) {
			return errReserved
		}
	}
	if !own {
		return nil
	}
	// Any other message there may be the owner's answer. Only those that the
	// service sent are known not to be.
	for _, id := range messages {
		ours, err := s.Approvals.SentByUs(ctx, self, id)
		if err != nil {
			return fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		if !ours {
			return errReserved
		}
	}
	return nil
}

// ownBots are the owner bots and approval bots of all tenants, by Telegram id.
// all is false when one of them could not be identified.
func (s *Service) ownBots(ctx context.Context) (ids map[int64]bool, all bool, err error) {
	ids, all = map[int64]bool{}, true
	for _, bots := range []map[string]engine.Account{s.OwnerBots, s.ApprovalBots} {
		for _, bot := range bots {
			id, err := s.telegramID(ctx, bot)
			if err != nil {
				return nil, false, err
			}
			ids[id], all = true, all && id != 0
		}
	}
	return ids, all, nil
}

// telegramID is the Telegram user of an account, or 0 when it is not known: as
// it was on the first connection, or else as a bot's token or the person's
// connection says now.
func (s *Service) telegramID(ctx context.Context, a engine.Account) (int64, error) {
	if s.Identities != nil {
		if who, known, err := s.Identities.Get(ctx, a); err != nil {
			return 0, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		} else if known {
			return who.ID, nil
		}
	}
	if s.BotID != nil {
		if id := s.BotID(a); id != 0 {
			return id, nil
		}
	}
	if s.Bots[a] || a == s.OwnerBots[a.Tenant] || a == s.ApprovalBots[a.Tenant] {
		return 0, nil // the chat that a bot calls its own is its owner's
	}
	id, _ := userID(s.ownChat(ctx, a))
	return id, nil
}

// userID is the Telegram user that a private chat is with.
func userID(chat string) (int64, bool) {
	digits, ok := strings.CutPrefix(chat, "user:")
	id, err := strconv.ParseInt(digits, 10, 64)
	return id, ok && err == nil && id > 0
}

// reservedBot is reserved for a bot that is named by its username, and returns
// the chat with it.
func (s *Service) reservedBot(ctx context.Context, a engine.Account, name string) (string, error) {
	info, err := s.Chats.ResolveBot(ctx, a, name)
	if err != nil {
		if !notApplied(err) {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		return "", err
	}
	if _, ok := userID(info.ID); !ok {
		return "", errReserved
	}
	return info.ID, s.reserved(ctx, a, info.ID, nil, 0)
}

// savedCards are the requests whose cards wait in Saved Messages, by the
// Telegram user whose they are.
func (s *Service) savedCards(ctx context.Context) (map[int64][]approval.Request, error) {
	pending, err := s.Approvals.PendingCards(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	cards := map[int64][]approval.Request{}
	for _, r := range pending {
		if user, ok := userID(r.CardChat); ok && !s.botCard(r) {
			cards[user] = append(cards[user], r)
		}
	}
	return cards, nil
}

// turns lets one at a time work for a key: in a person's Saved Messages, by
// their Telegram user, or at the cards of an access, by its credential.
type turns[K comparable] struct {
	mu   sync.Mutex
	held map[K]chan struct{}
}

// take waits for the key's turn until ctx ends, and returns what ends it.
func (t *turns[K]) take(ctx context.Context, key K) (release func(), err error) {
	t.mu.Lock()
	if t.held == nil {
		t.held = map[K]chan struct{}{}
	}
	turn := t.held[key]
	if turn == nil {
		turn = make(chan struct{}, 1)
		t.held[key] = turn
	}
	t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// turnTime bounds one change that holds a person's turn.
const turnTime = 30 * time.Second

// inTurn makes the request of a write that the gate let through. Posting a
// card, an agent's change and reading the owner's answers take turns in a
// person's Saved Messages: a card that was sent since is seen here, before the
// request, and what is sent is on record before anyone takes it for an answer.
// Other chats need no turn.
func (s *Service) inTurn(ctx context.Context, c *call, do func(ctx context.Context) (sent []int, err error)) error {
	self, own, err := s.ownSaved(ctx, c.a, c.target)
	if err != nil {
		return err
	}
	if !own {
		_, err := do(ctx)
		return err
	}
	turn, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	release, err := s.saved.take(turn, self)
	if err != nil {
		return fmt.Errorf("%w: Saved Messages are busy: %w", engine.ErrNotSent, err)
	}
	defer release()
	if _, err := s.untouchable(turn, c); err != nil {
		return err
	}
	if err := s.stillAsked(turn); err != nil { // the turn can have taken long
		return err
	}
	sent, err := do(turn)
	if err != nil {
		return err
	}
	sent = slices.DeleteFunc(slices.Clone(sent), func(id int) bool { return id <= 0 })
	if err := s.Approvals.KeepSent(context.WithoutCancel(ctx), self, sent...); err != nil {
		// It is sent. Agents cannot change it while a card waits.
		s.note("a message to Saved Messages is not on record", err)
	}
	return nil
}

// ownSaved reports whether a chat is, or may be, the account's own: its Saved
// Messages. user is whose they are.
func (s *Service) ownSaved(ctx context.Context, a engine.Account, chat string) (user int64, own bool, err error) {
	user, private := userID(chat)
	if !private || s.Approvals == nil || s.Bots[a] {
		return 0, false, nil
	}
	self, err := s.telegramID(ctx, a)
	return user, self == 0 || self == user, err
}

// sentNow are the numbers of messages that were sent, for the record. One left
// for later has no number in the chat yet.
func sentNow(at time.Time, ids ...int) []int {
	if !at.IsZero() {
		return nil
	}
	return ids
}

// answersPage is how many messages are looked at for answers in one turn.
const answersPage = 100

// readAnswers looks in Saved Messages for the owner's answers to the cards that
// wait there. all is false when some may be unread.
func (s *Service) readAnswers(ctx context.Context) (all bool) {
	cards, err := s.savedCards(ctx)
	if err != nil {
		s.logWarn("approval cards not read", "err", err)
		return false
	}
	all = true
	for _, user := range slices.Sorted(maps.Keys(cards)) {
		for more := true; more; {
			if more, err = s.readPage(ctx, user); err != nil {
				s.logWarn("approval replies not read", "account", cards[user][0].CardAccount, "err", err)
				all = false
				break
			}
		}
	}
	return all
}

// answer is the owner's reply to a card.
type answer struct {
	request approval.Request
	message int
	yes     bool
	at      time.Time // when they wrote it
}

// readPage acts on the answers among the next messages of a person, and moves
// the stored position on behind each. After a fault it stays before the answer
// that was not acted on, which the next look finds again; one that was acted on
// finds its request decided. more is true when there may be another page.
func (s *Service) readPage(ctx context.Context, user int64) (more bool, err error) {
	answers, last, full, err := s.nextAnswers(ctx, user)
	if err != nil {
		return false, err
	}
	// Outside of the turn: what is approved may go to the same chat.
	ctx, end, err := s.Work.Write(ctx)
	if err != nil {
		return false, err
	}
	defer end()
	for _, x := range answers {
		carry, err := s.decide(ctx, x.request, x.yes, x.at)
		if err != nil {
			return false, err
		}
		s.beside(ctx, carry)
		if err := s.Approvals.SetAnswersRead(ctx, user, x.message); err != nil {
			return false, err
		}
	}
	if last == 0 {
		return false, nil // nothing new
	}
	return full, s.Approvals.SetAnswersRead(ctx, user, last)
}

// nextAnswers reads the messages after the stored position, or after the oldest
// card that waits. It returns the answers among them, the last message it read, 0
// for none, and whether the page was full. The cards are read in the same turn, so that no reply to a new card is passed
// over.
func (s *Service) nextAnswers(ctx context.Context, user int64) (answers []answer, last int, full bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	release, err := s.saved.take(ctx, user)
	if err != nil {
		return nil, 0, false, err
	}
	defer release()
	all, err := s.savedCards(ctx)
	if err != nil || len(all[user]) == 0 {
		return nil, 0, false, err
	}
	from, err := s.Approvals.AnswersRead(ctx, user)
	if err != nil {
		return nil, 0, false, err
	}
	cards, oldest := map[int]approval.Request{}, 0
	var accounts []engine.Account
	for _, r := range all[user] {
		cards[r.CardMessage] = r
		if oldest == 0 || r.CardMessage < oldest {
			oldest = r.CardMessage
		}
		if a := (engine.Account{Tenant: r.Tenant, User: r.CardAccount}); !slices.Contains(accounts, a) {
			accounts = append(accounts, a)
		}
	}
	from = max(from, oldest)
	var page engine.HistoryPage
	for _, a := range accounts { // all of them are this person
		page, err = s.Chats.ChatHistory(ctx, a, "user:"+strconv.FormatInt(user, 10), engine.HistoryQuery{AfterID: from, Limit: answersPage})
		if err == nil {
			break
		}
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !page.End {
		last = page.Next // also past what cannot be shown
	}
	for _, m := range page.Messages {
		if m.ID <= from {
			continue
		}
		last = max(last, m.ID)
		// An answer is a reply to the card itself, sent after it, that says yes
		// or no.
		r, isCard := cards[m.ReplyTo]
		word := strings.ToLower(strings.Trim(strings.TrimSpace(m.Text), ".!"))
		if !isCard || m.ID <= r.CardMessage || !yesWords[word] && !noWords[word] {
			continue
		}
		ours, err := s.Approvals.SentByUs(ctx, user, m.ID)
		if err != nil {
			return nil, 0, false, err
		}
		if ours {
			s.logWarn("a reply to an approval card is the service's own and does not count", "approval", r.ID, "message", m.ID)
			continue
		}
		answers = append(answers, answer{r, m.ID, yesWords[word], m.Date})
	}
	return answers, last, !page.End, nil
}
