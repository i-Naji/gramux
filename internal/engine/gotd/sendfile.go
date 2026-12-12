package gotd

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

// Upload implements engine.FileSender: gotd's uploader sends the file in
// parts, and messages.uploadMedia makes them a photo or document Telegram
// keeps, which can be sent again without another upload.
func (e *Engine) Upload(ctx context.Context, a engine.Account, chatID string, f engine.OutFile) (engine.Upload, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return engine.Upload{}, err
	}
	return uploadWith(ctx, c.API, in, f)
}

// uploadWith uploads a file as the account api is, for peer in.
func uploadWith(ctx context.Context, api *tg.Client, in tg.InputPeerClass, f engine.OutFile) (engine.Upload, error) {
	body, err := f.Open()
	if err != nil {
		return engine.Upload{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	defer func() { _ = body.Close() }()
	file, err := uploader.NewUploader(api).Upload(ctx, uploader.NewUpload(f.Name, body, f.Size))
	if err != nil {
		return engine.Upload{}, notSent("upload", err)
	}
	var media tg.InputMediaClass = &tg.InputMediaUploadedPhoto{File: file}
	if f.Kind != engine.AsPhoto {
		media = &tg.InputMediaUploadedDocument{File: file, MimeType: f.MimeType, Attributes: attributes(f)}
	}
	kept, err := api.MessagesUploadMedia(ctx, &tg.MessagesUploadMediaRequest{Peer: in, Media: media})
	if err != nil {
		return engine.Upload{}, notSent("upload", err)
	}
	switch v := kept.(type) {
	case *tg.MessageMediaPhoto:
		if p, ok := v.Photo.(*tg.Photo); ok {
			return engine.Upload{Handle: &tg.InputMediaPhoto{ID: p.AsInput()}}, nil
		}
	case *tg.MessageMediaDocument:
		if d, ok := v.Document.(*tg.Document); ok {
			return engine.Upload{Handle: &tg.InputMediaDocument{ID: d.AsInput()}}, nil
		}
	}
	return engine.Upload{}, fmt.Errorf("%w: Telegram kept the file as %T", engine.ErrNotSent, kept)
}

// attributes tell Telegram how to show a document. A voice or video note
// has no file name: with one it would be shown as a file.
func attributes(f engine.OutFile) []tg.DocumentAttributeClass {
	switch f.Kind {
	case engine.AsVoice:
		return []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{Voice: true, Duration: int(math.Round(f.Length.Seconds()))}}
	case engine.AsVideoNote:
		return []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{RoundMessage: true, Duration: f.Length.Seconds(), W: f.Side, H: f.Side}}
	}
	return []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: f.Name}}
}

// notSent marks a failure on the way to a send: whatever Telegram said,
// no message went out.
func notSent(what string, err error) error {
	return fmt.Errorf("%w: %s: %w", engine.ErrNotSent, what, classify(err))
}

// mediaOf is the uploaded media a handle holds.
func mediaOf(up engine.Upload) (tg.InputMediaClass, error) {
	m, ok := up.Handle.(tg.InputMediaClass)
	if !ok {
		return nil, fmt.Errorf("%w: not an upload of this engine", engine.ErrNotSent)
	}
	return m, nil
}

// SendFile implements engine.FileSender with messages.sendMedia.
func (e *Engine) SendFile(ctx context.Context, a engine.Account, chatID string, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	return sendFileWith(ctx, c.API, in, id, up, caption, o)
}

// sendFileWith sends an uploaded file as the account api is.
func sendFileWith(ctx context.Context, api *tg.Client, in tg.InputPeerClass, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error) {
	media, err := mediaOf(up)
	if err != nil {
		return 0, err
	}
	req := &tg.MessagesSendMediaRequest{Peer: in, Media: media, Message: caption, RandomID: id}
	schedule(req, o)
	res, err := api.MessagesSendMedia(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}

// SendAlbum implements engine.ChatExtras with messages.sendMultiMedia.
func (e *Engine) SendAlbum(ctx context.Context, a engine.Account, chatID string, firstID int64, files []engine.Upload, caption string, o engine.SendOptions) ([]int, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	req := &tg.MessagesSendMultiMediaRequest{Peer: in}
	randoms := make([]int64, len(files))
	for i, up := range files {
		media, err := mediaOf(up)
		if err != nil {
			return nil, err
		}
		randoms[i] = firstID + int64(i)
		single := tg.InputSingleMedia{Media: media, RandomID: randoms[i]}
		if i == 0 {
			single.Message = caption // the album's
		}
		req.MultiMedia = append(req.MultiMedia, single)
	}
	schedule(req, o)
	res, err := c.API.MessagesSendMultiMedia(ctx, req)
	if err != nil {
		return nil, sendErr(err)
	}
	return forwarded(res, randoms), nil
}

// sendTarget addresses a chat to send to: a chat off the list is
// ErrNotFound, any other failure ErrNotSent.
func (e *Engine) sendTarget(ctx context.Context, a engine.Account, chatID string) (*Client, tg.InputPeerClass, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil && !errors.Is(err, engine.ErrNotFound) {
		err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	return c, in, err
}
