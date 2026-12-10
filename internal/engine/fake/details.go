package fake

import (
	"fmt"

	"github.com/i-Naji/gramux/internal/engine"
)

// The calls below record what they were asked as LastAsk and answer with
// one fixed thing each.

func (e *Engine) ask(a engine.Account, op, chatID, format string, args ...any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, op, chatID); err != nil {
		return err
	}
	e.LastAsk = op + " " + chatID + " " + fmt.Sprintf(format, args...)
	return nil
}
