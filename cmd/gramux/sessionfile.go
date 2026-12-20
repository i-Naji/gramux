package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram/dcs"
	"github.com/i-Naji/gramux/internal/private"
)

// readSession reads a login from a file: a session string, or the .session
// database that Telethon and Pyrogram keep. from names what it was.
func readSession(ctx context.Context, path string) (data *session.Data, from string, err error) {
	if err := refuseOpen("--session-file", path); err != nil {
		return nil, "", err
	}
	if isSQLite(path) {
		data, err = sqliteSession(ctx, path)
		return data, "session file", err
	}
	raw, err := private.Read(path)
	if err != nil {
		return nil, "", err
	}
	if data, err = session.StringSession(strings.TrimSpace(string(raw))); err != nil {
		return nil, "", errors.New("the file holds neither a session string of Telethon, Pyrogram, GramJS or gogram, nor a .session file of Telethon or Pyrogram")
	}
	return data, "session string", nil
}

// isSQLite reports whether a file is an SQLite database.
func isSQLite(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 16)
	_, err = io.ReadFull(f, head)
	return err == nil && bytes.Equal(head, []byte("SQLite format 3\x00"))
}

// sqliteSession reads the login of a Telethon or Pyrogram database. The file is
// neither changed nor locked, and no file is made beside it.
func sqliteSession(ctx context.Context, path string) (*session.Data, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.ToSlash(abs)
	if !strings.HasPrefix(abs, "/") {
		abs = "/" + abs // C:/x
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}).String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, `SELECT * FROM sessions`)
	if err != nil {
		return nil, errors.New("the database is not a session of Telethon or Pyrogram")
	}
	defer func() { _ = rows.Close() }()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var found []*session.Data
	for rows.Next() {
		row := make([]any, len(names))
		into := make([]any, len(names))
		for i := range row {
			into[i] = &row[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		col := map[string]any{}
		for i, n := range names {
			col[n] = row[i]
		}
		if n, _ := col["test_mode"].(int64); n != 0 {
			return nil, errors.New("the session is of Telegram's test servers")
		}
		dc, _ := col["dc_id"].(int64)
		raw, _ := col["auth_key"].([]byte)
		var key crypto.Key
		if len(raw) != len(key) || dc < 1 || dc > 5 {
			continue // not signed in
		}
		copy(key[:], raw)
		id := key.WithID().ID
		d := &session.Data{DC: int(dc), AuthKey: key[:], AuthKeyID: id[:]}
		host, _ := col["server_address"].(string)
		port, _ := col["port"].(int64)
		if d.Addr = net.JoinHostPort(host, strconv.FormatInt(port, 10)); host == "" || port == 0 {
			d.Addr = dcAddress(d.DC)
		}
		found = append(found, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the session file: %w", err)
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("the session file holds %d logins, not one", len(found))
	}
	return found[0], nil
}

// dcAddress is the public address of one of Telegram's data centres.
func dcAddress(dc int) string {
	for _, o := range dcs.Prod().Options {
		if o.ID == dc && !o.Ipv6 && !o.TCPObfuscatedOnly && !o.CDN && !o.MediaOnly {
			return net.JoinHostPort(o.IPAddress, strconv.Itoa(o.Port))
		}
	}
	return ""
}
