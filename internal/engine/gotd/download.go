package gotd

import (
	"context"
	"fmt"
	"io"
	"mime"
	"strconv"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/downloader/fileref"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.FileFetcher = (*Engine)(nil)

// DownloadFile implements engine.FileFetcher with gotd's downloader, which
// fetches the file in parts and follows Telegram's file locations.
func (e *Engine) DownloadFile(ctx context.Context, a engine.Account, chatID string, msgID int, max int64, w io.Writer) (engine.FileInfo, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return engine.FileInfo{}, err
	}
	space, id, _ := ParseChatID(chatID)
	m, err := c.chatMessage(ctx, space, id, msgID)
	if err != nil {
		return engine.FileInfo{}, err
	}
	loc, info, ok := fileOf(m)
	if !ok {
		return engine.FileInfo{}, fmt.Errorf("%w: message %d of %s carries no file", engine.ErrNotFound, msgID, chatID)
	}
	if info.Size > max {
		return info, fmt.Errorf("%w: %d bytes, the limit is %d", engine.ErrTooLarge, info.Size, max)
	}
	// A file reference runs out after a while; the message gives a new one.
	return info, fetch(ctx, downloader.NewDownloader().Download(c.API, loc).WithRefresh(fileref.Message(c.API, in, msgID, loc)), max, w)
}

// fetch writes a file of at most max bytes to w. Into a file the parts are
// fetched several at a time and written where they belong.
func fetch(ctx context.Context, d *downloader.Builder, max int64, w io.Writer) error {
	if at, ok := w.(io.WriterAt); ok {
		_, err := d.WithThreads(downloadThreads).Parallel(ctx, &capWriterAt{w: at, limit: max})
		return classify(err)
	}
	_, err := d.Stream(ctx, &capWriter{w: w, left: max})
	return classify(err)
}

// downloadThreads is how many parts of one file are fetched at once.
const downloadThreads = 4

// capWriterAt refuses to write past a limit, whatever the server sends.
type capWriterAt struct {
	w     io.WriterAt
	limit int64
}

func (c *capWriterAt) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off+int64(len(p)) > c.limit {
		return 0, fmt.Errorf("%w: the server sent more than announced", engine.ErrTooLarge)
	}
	return c.w.WriteAt(p, off)
}

// chatMessage fetches one message and checks that it is in the chat.
func (c *Client) chatMessage(ctx context.Context, ns string, id int64, msgID int) (*tg.Message, error) {
	found, err := c.chatMessages(ctx, ns, id, []int{msgID})
	if err != nil {
		return nil, err
	}
	if m, ok := found[msgID]; ok {
		return m, nil
	}
	return nil, fmt.Errorf("%w: no message %d in %s:%d", engine.ErrNotFound, msgID, ns, id)
}

// chatMessages fetches messages by ID and keeps the ones in the chat: the
// message IDs of private chats and basic groups are the account's, shared
// across chats. A message that is not there is missing from the result.
func (c *Client) chatMessages(ctx context.Context, ns string, id int64, msgIDs []int) (map[int]*tg.Message, error) {
	found, _, err := c.chatMessagesWith(ctx, ns, id, msgIDs)
	return found, err
}

// chatMessagesWith is chatMessages with the people and chats they speak of.
func (c *Client) chatMessagesWith(ctx context.Context, ns string, id int64, msgIDs []int) (map[int]*tg.Message, entities, error) {
	kind := kindOf(ns)
	in, ok, err := c.chatInput(ctx, kind, id)
	if err != nil {
		return nil, entities{}, err
	}
	found := map[int]*tg.Message{}
	if !ok {
		return found, entities{}, nil
	}
	ids := make([]tg.InputMessageClass, 0, len(msgIDs))
	for _, m := range msgIDs {
		ids = append(ids, &tg.InputMessageID{ID: m})
	}
	var res tg.MessagesMessagesClass
	if ch, isChannel := in.(*tg.InputPeerChannel); isChannel {
		res, err = c.API.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: ids,
		})
	} else {
		res, err = c.API.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, entities{}, classify(err)
	}
	msgs, _ := messages(res)
	_, ents := rendered(res)
	want := map[int]bool{}
	for _, m := range msgIDs {
		want[m] = true
	}
	for _, mc := range msgs {
		m, ok := mc.(*tg.Message)
		if !ok || !want[m.ID] {
			continue
		}
		k, pid := space(m.PeerID)
		if chatID(k, pid) == chatID(kind, id) {
			found[m.ID] = m
		}
	}
	return found, ents, nil
}

// photoFile returns where the largest size of a photo is and what it is.
func photoFile(p *tg.Photo) (tg.InputFileLocationClass, engine.FileInfo, bool) {
	best, size := "", 0
	for _, s := range p.Sizes {
		switch ps := s.(type) {
		case *tg.PhotoSize:
			if ps.Size > size {
				best, size = ps.Type, ps.Size
			}
		case *tg.PhotoSizeProgressive:
			if n := len(ps.Sizes); n > 0 && ps.Sizes[n-1] > size {
				best, size = ps.Type, ps.Sizes[n-1]
			}
		}
	}
	if best == "" {
		return nil, engine.FileInfo{}, false
	}
	loc := &tg.InputPhotoFileLocation{ID: p.ID, AccessHash: p.AccessHash, FileReference: p.FileReference, ThumbSize: best}
	return loc, engine.FileInfo{Name: "photo.jpg", MimeType: "image/jpeg", Size: int64(size), Media: "photo"}, true
}

// fileOf returns where a message's file is and what it is.
func fileOf(m *tg.Message) (tg.InputFileLocationClass, engine.FileInfo, bool) {
	switch v := m.Media.(type) {
	case *tg.MessageMediaPhoto:
		p, ok := v.Photo.(*tg.Photo)
		if !ok {
			return nil, engine.FileInfo{}, false
		}
		return photoFile(p)
	case *tg.MessageMediaDocument:
		d, ok := v.Document.(*tg.Document)
		if !ok {
			return nil, engine.FileInfo{}, false
		}
		info := engine.FileInfo{MimeType: d.MimeType, Size: d.Size, Media: mediaKind(v)}
		for _, a := range d.Attributes {
			if f, ok := a.(*tg.DocumentAttributeFilename); ok {
				info.Name = f.FileName
			}
		}
		if info.Name == "" {
			info.Name = "file-" + strconv.FormatInt(d.ID, 10)
			if exts, _ := mime.ExtensionsByType(d.MimeType); len(exts) > 0 {
				info.Name += exts[0]
			}
		}
		loc := &tg.InputDocumentFileLocation{ID: d.ID, AccessHash: d.AccessHash, FileReference: d.FileReference}
		return loc, info, true
	}
	return nil, engine.FileInfo{}, false
}

// capWriter refuses to write past a limit, whatever the server sends.
type capWriter struct {
	w    io.Writer
	left int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, fmt.Errorf("%w: the server sent more than announced", engine.ErrTooLarge)
	}
	c.left -= int64(len(p))
	return c.w.Write(p)
}
