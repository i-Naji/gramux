package gotd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/gotd/td/session"
	"github.com/gotd/td/session/tdesktop"
)

// AuthSource is an authorization the account uses in place: Telegram
// Desktop's tdata folder, or a file holding a session string of Telethon,
// Pyrogram, GramJS or gogram. It is read on every connection and never
// written: what the client would save stays in memory for that connection.
type AuthSource struct {
	TData        string
	TDataAccount int    // which account of the tdata folder, from 0
	PasscodeFile string // Telegram Desktop's local passcode, if it has one
	StringFile   string
}

// Describe names the kind of source, without its path or contents.
func (s AuthSource) Describe() string {
	if s.TData != "" {
		return "Telegram Desktop's tdata"
	}
	return "a session string"
}

// Data reads the authorization.
func (s AuthSource) Data() (*session.Data, error) {
	switch {
	case (s.TData == "") == (s.StringFile == ""):
		return nil, errors.New("gotd: an authorization source names either a tdata folder or a session string file")
	case s.StringFile != "":
		raw, err := os.ReadFile(s.StringFile)
		if err != nil {
			return nil, err
		}
		data, err := session.StringSession(strings.TrimSpace(string(raw)))
		if err != nil {
			return nil, errors.New("gotd: the file does not hold a session string of a known library")
		}
		return data, nil
	}
	var passcode []byte
	if s.PasscodeFile != "" {
		raw, err := os.ReadFile(s.PasscodeFile)
		if err != nil {
			return nil, err
		}
		passcode = []byte(strings.TrimRight(string(raw), "\r\n"))
	}
	accounts, err := tdesktop.Read(s.TData, passcode)
	if err != nil {
		return nil, fmt.Errorf("gotd: read the tdata folder: %w", err)
	}
	if s.TDataAccount < 0 || s.TDataAccount >= len(accounts) {
		return nil, fmt.Errorf("gotd: the tdata folder holds %d accounts; asked for number %d", len(accounts), s.TDataAccount)
	}
	return session.TDesktopSession(accounts[s.TDataAccount])
}

// Storage returns a session storage for one connection, filled from the
// source.
func (s AuthSource) Storage(ctx context.Context) (session.Storage, error) {
	data, err := s.Data()
	if err != nil {
		return nil, err
	}
	return memory(ctx, data)
}

// memory is a session storage that holds data and forgets what is stored.
func memory(ctx context.Context, data *session.Data) (session.Storage, error) {
	mem := new(session.StorageMemory)
	if err := (&session.Loader{Storage: mem}).Save(ctx, data); err != nil {
		return nil, err
	}
	return mem, nil
}
