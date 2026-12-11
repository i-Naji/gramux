// Package botscript is a small scripted bot: a shop with an inline menu, an
// order step and a reply keyboard. The fixture engine and the scripted
// Telegram both run it, so bot conversations can be tested on both engines
// without a real bot.
package botscript

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Username is the scripted bot.
const Username = "@shop_bot"

// Person is the username of a person's account next to the bot. No lane may
// treat it as a bot.
const Person = "some_person"

// Title is its display name.
const Title = "Shop"

// Button is an inline button as Telegram holds it.
type Button struct {
	Text string
	Data string // callback data; empty for a link
	URL  string
}

// Message is one message of the chat.
type Message struct {
	ID     int
	Out    bool
	Text   string
	Date   time.Time
	Edited time.Time
	Inline [][]Button
	Reply  [][]string

	visibleAt int // reads after which the message shows
}

// Answer is the bot's answer to a press.
type Answer struct {
	Text  string
	Alert bool
}

// Chat is the chat of one account with the bot.
type Chat struct {
	mu     sync.Mutex
	base   time.Time
	msgs   []*Message
	next   int
	sent   map[int64]int
	orders int
	reads  int
	// Lag is how many reads pass before a message of the bot shows, as
	// when the bot takes a moment to answer.
	Lag int
}

// NewChat starts an empty chat. Message dates count up from base.
func NewChat(base time.Time) *Chat {
	return &Chat{base: base, next: 5001, sent: map[int64]int{}}
}

func home(param string) (string, [][]Button) {
	text := "Welcome to Shop. Choose:"
	if param != "" {
		text = fmt.Sprintf("Welcome to Shop (%s). Choose:", param)
	}
	return text, [][]Button{
		{{Text: "Plans", Data: "plans"}, {Text: "Help", Data: "help"}},
		{{Text: "Website", URL: "https://example.org/shop"}},
	}
}

func (c *Chat) add(m *Message) *Message {
	m.ID = c.next
	m.Date = c.base.Add(time.Duration(c.next-5000) * time.Second)
	if !m.Out {
		m.visibleAt = c.reads + c.Lag
	}
	c.next++
	c.msgs = append(c.msgs, m)
	return m
}

func (c *Chat) user(id int64, text string) (int, bool) {
	if prior, dup := c.sent[id]; dup {
		return prior, true
	}
	m := c.add(&Message{Out: true, Text: text})
	c.sent[id] = m.ID
	return m.ID, false
}

// Start is the account sending /start. dup is true when the identifier was
// used before; nothing is sent then.
func (c *Chat) Start(id int64, param string) (msgID int, dup bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	text := "/start"
	if param != "" {
		text += " " + param
	}
	if msgID, dup = c.user(id, text); dup {
		return msgID, true
	}
	welcome, keys := home(param)
	c.add(&Message{Text: welcome, Inline: keys})
	return msgID, false
}

// Send is the account sending text.
func (c *Chat) Send(id int64, text string) (msgID int, dup bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if msgID, dup = c.user(id, text); dup {
		return msgID, true
	}
	switch {
	case text == "/start" || strings.HasPrefix(text, "/start "):
		welcome, keys := home(strings.TrimSpace(strings.TrimPrefix(text, "/start")))
		c.add(&Message{Text: welcome, Inline: keys})
	case text == "/channel":
		// Many bots will not go on until the account is in their channel.
		c.add(&Message{Text: "Join our channel to continue.", Inline: [][]Button{
			{{Text: "I joined", Data: "joined"}},
			{{Text: "Channel", URL: "https://t.me/a_channel"}},
		}})
	case text == "Cancel order":
		// The order's message goes, as shop bots clear what is settled.
		for i := len(c.msgs) - 1; i >= 0; i-- {
			if m := c.msgs[i]; !m.Out && strings.HasPrefix(m.Text, "Order #") {
				c.msgs = append(c.msgs[:i], c.msgs[i+1:]...)
				break
			}
		}
		c.add(&Message{Text: "Order cancelled."})
	default:
		c.add(&Message{Text: "You said: " + text})
	}
	return msgID, false
}

// Press is the account pressing the button that carries data on a message.
// found is false when the message has no such button.
func (c *Chat) Press(msgID int, data string) (ans Answer, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var m *Message
	for _, x := range c.msgs {
		if x.ID == msgID && !x.Out {
			m = x
		}
	}
	if m == nil {
		return Answer{}, false
	}
	has := false
	for _, row := range m.Inline {
		for _, b := range row {
			has = has || (b.Data == data && data != "")
		}
	}
	if !has {
		return Answer{}, false
	}
	edit := func(text string, keys [][]Button) {
		m.Text, m.Inline = text, keys
		m.Edited = c.base.Add(time.Duration(c.next-5000) * time.Second)
	}
	switch data {
	case "plans":
		edit("Plans:", [][]Button{
			{{Text: "1 month", Data: "buy1"}, {Text: "3 months", Data: "buy3"}},
			{{Text: "Back", Data: "home"}},
		})
	case "home":
		text, keys := home("")
		edit(text, keys)
	case "help":
		return Answer{Text: "Send /start to begin"}, true
	case "joined":
		return Answer{Text: "Thank you"}, true
	case "buy1", "buy3":
		c.orders++
		months := map[string]string{"buy1": "1 month", "buy3": "3 months"}[data]
		c.add(&Message{
			Text:  fmt.Sprintf("Order #%d for %s. Send your email.", c.orders, months),
			Reply: [][]string{{"Cancel order"}},
		})
		return Answer{Text: "Order created", Alert: true}, true
	}
	return Answer{}, true
}

// Delete is the bot deleting one of the chat's messages. It reports whether
// there was such a message.
func (c *Chat) Delete(id int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, m := range c.msgs {
		if m.ID == id {
			c.msgs = append(c.msgs[:i], c.msgs[i+1:]...)
			return true
		}
	}
	return false
}

// Orders is how many orders the bot took.
func (c *Chat) Orders() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.orders
}

// Messages returns the messages that show, oldest first. Each call counts
// as one read for Lag.
func (c *Chat) Messages() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	var out []Message
	for _, m := range c.msgs {
		if m.Out || m.visibleAt < c.reads {
			out = append(out, *m)
		}
	}
	return out
}
