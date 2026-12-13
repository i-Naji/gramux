package gotd

import (
	"context"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

type pollKey struct {
	chat  string
	after int
}
type poll struct {
	done     chan struct{}
	cancel   context.CancelFunc
	users    int
	messages []engine.ChatMessage
	err      error
}

// A client owns one poll per cursor. Each caller already holds an account
// lease and can leave independently, including the caller that started it.
func (c *Client) poll(ctx context.Context, key pollKey, look time.Duration, read func(context.Context) ([]engine.ChatMessage, error)) ([]engine.ChatMessage, int, error) {
	c.pollMu.Lock()
	if c.polls == nil {
		c.polls = make(map[pollKey]*poll)
	}
	p := c.polls[key]
	if p == nil {
		run, cancel := context.WithCancel(context.WithoutCancel(ctx))
		p = &poll{done: make(chan struct{}), cancel: cancel}
		c.polls[key] = p
		if err := c.Go.run(c.Log, "wait for messages", func(ctx context.Context) {
			defer context.AfterFunc(ctx, cancel)()
			defer cancel()
			defer func() {
				c.pollMu.Lock()
				if c.polls[key] == p {
					delete(c.polls, key)
				}
				close(p.done)
				c.pollMu.Unlock()
			}()
			for {
				p.err = recovery.Do(c.Log, "wait for messages", func() (err error) {
					p.messages, err = read(run)
					return err
				})
				if p.err != nil || len(p.messages) > 0 {
					return
				}
				timer := time.NewTimer(look)
				select {
				case <-run.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				look = min(5*time.Second, look*2)
			}
		}); err != nil {
			cancel()
			delete(c.polls, key)
			c.pollMu.Unlock()
			return nil, key.after, err
		}
	}
	p.users++
	c.pollMu.Unlock()
	defer func() {
		c.pollMu.Lock()
		defer c.pollMu.Unlock()
		p.users--
		if p.users == 0 {
			if c.polls[key] == p {
				delete(c.polls, key)
			}
			p.cancel()
		}
	}()
	select {
	case <-ctx.Done():
		return nil, key.after, engine.WaitOver(ctx)
	case <-p.done:
		newest := key.after
		if len(p.messages) > 0 {
			newest = p.messages[len(p.messages)-1].ID
		}
		return p.messages, newest, p.err
	}
}
