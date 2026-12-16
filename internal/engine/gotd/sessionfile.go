package gotd

import (
	"context"
	"sync"

	"github.com/gotd/td/session"

	"github.com/i-Naji/gramux/internal/private"
)

// sessionFile is a session on disk. Only the user can read it, wherever its
// folder is, and a crash while it is stored leaves the one before.
type sessionFile struct {
	file session.FileStorage
	mu   sync.Mutex
}

func (s *sessionFile) LoadSession(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file.LoadSession(ctx)
}

func (s *sessionFile) StoreSession(_ context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return private.Write(s.file.Path, data)
}
