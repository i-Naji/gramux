package script

import (
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// GiveFile puts a document in a private chat and returns its message ID.
func (s *Server) GiveFile(peerID int64, name, mimeType string, data []byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := int64(9000 + len(s.files))
	s.addFile(id, data)
	doc := &tg.Document{ID: id, AccessHash: hashOf(id), FileReference: []byte("ref"), MimeType: mimeType, Size: int64(len(data)),
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: name}}}
	return s.post(peerID, &tg.Message{Media: &tg.MessageMediaDocument{Document: doc}})
}

// GiveFileAnnounced puts a document whose announced size differs from its
// contents in a private chat.
func (s *Server) GiveFileAnnounced(peerID int64, name string, data []byte, announced int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := int64(9000 + len(s.files))
	s.addFile(id, data)
	doc := &tg.Document{ID: id, AccessHash: hashOf(id), FileReference: []byte("ref"), MimeType: "application/octet-stream", Size: announced,
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: name}}}
	return s.post(peerID, &tg.Message{Media: &tg.MessageMediaDocument{Document: doc}})
}

// GivePhoto puts a photo in a private chat and returns its message ID.
func (s *Server) GivePhoto(peerID int64, data []byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.post(peerID, &tg.Message{Media: &tg.MessageMediaPhoto{Photo: s.photo(int64(9000+len(s.files)), data)}})
}

// KeepPhoto makes a photo that can be downloaded, in no chat.
func (s *Server) KeepPhoto(id int64, data []byte) *tg.Photo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.photo(id, data)
}

func (s *Server) photo(id int64, data []byte) *tg.Photo {
	s.addFile(id, data)
	return &tg.Photo{ID: id, AccessHash: hashOf(id), FileReference: []byte("ref"), Date: 1600, Sizes: []tg.PhotoSizeClass{
		&tg.PhotoStrippedSize{Type: "i", Bytes: []byte{1}},
		&tg.PhotoSize{Type: "m", W: 10, H: 10, Size: 10},
		&tg.PhotoSize{Type: "y", W: 100, H: 100, Size: len(data)},
	}}
}

// getFile answers upload.getFile for the files given to chats.
func (s *Server) getFile(req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	s.calls["get_file"]++
	var id, hash int64
	thumb := ""
	switch v := req.Location.(type) {
	case *tg.InputDocumentFileLocation:
		id, hash = v.ID, v.AccessHash
	case *tg.InputPhotoFileLocation:
		id, hash, thumb = v.ID, v.AccessHash, v.ThumbSize
	default:
		return nil, rpc("LOCATION_INVALID")
	}
	data, ok := s.files[id]
	if thumb == "m" && len(data) > 10 {
		data = data[:10] // the small size of a photo is a small file
	}
	if !ok || hash != hashOf(id) {
		return nil, rpc("FILE_REFERENCE_INVALID")
	}
	from := min(int(req.Offset), len(data))
	to := min(from+req.Limit, len(data))
	return &tg.UploadFile{Type: &tg.StorageFileUnknown{}, Mtime: 1, Bytes: data[from:to]}, nil
}

// partWait marks a part in flight for a moment and records the most parts
// in flight at once.
func (s *Server) partWait() {
	s.partMu.Lock()
	s.inFlight++
	s.maxParts = max(s.maxParts, s.inFlight)
	s.partMu.Unlock()
	time.Sleep(5 * time.Millisecond)
	s.partMu.Lock()
	s.inFlight--
	s.partMu.Unlock()
}

// MaxParallelParts is the most file parts that were fetched at once.
func (s *Server) MaxParallelParts() int {
	s.partMu.Lock()
	defer s.partMu.Unlock()
	return s.maxParts
}

// SentFile is a file the account sent to a chat of the list.
type SentFile struct {
	Data           []byte
	Name, MimeType string
	Photo          bool
	Caption        string
}

// savePart keeps one uploaded part.
func (s *Server) savePart(fileID int64, part int, data []byte) {
	s.calls["save_part"]++
	if s.parts == nil {
		s.parts = map[int64]map[int][]byte{}
	}
	if s.parts[fileID] == nil {
		s.parts[fileID] = map[int][]byte{}
	}
	s.parts[fileID][part] = append([]byte(nil), data...)
}

// uploaded puts an uploaded file together from its parts.
func (s *Server) uploaded(f tg.InputFileClass) ([]byte, string, error) {
	var id int64
	var n int
	var name string
	switch v := f.(type) {
	case *tg.InputFile:
		id, n, name = v.ID, v.Parts, v.Name
	case *tg.InputFileBig:
		id, n, name = v.ID, v.Parts, v.Name
	default:
		return nil, "", rpc("FILE_PARTS_INVALID")
	}
	var out []byte
	for i := range n {
		p, ok := s.parts[id][i]
		if !ok {
			return nil, "", rpc("FILE_PARTS_INVALID")
		}
		out = append(out, p...)
	}
	return out, name, nil
}

// sendMedia answers messages.sendMedia with an uploaded photo or document,
// to a person or a basic group of the list.
func (s *Server) sendMedia(req *tg.MessagesSendMediaRequest) (tg.UpdatesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	if _, used := s.sink[req.RandomID]; used {
		return nil, true, rpc("RANDOM_ID_DUPLICATE")
	}
	sent := SentFile{Caption: req.Message}
	var media tg.MessageMediaClass
	id := int64(9000 + len(s.files))
	switch m := req.Media.(type) {
	case *tg.InputMediaPhoto, *tg.InputMediaDocument:
		file, ok := s.stored[keptID(m)]
		if !ok {
			return nil, true, rpc("MEDIA_INVALID")
		}
		sent, media = file, s.keptMedia[keptID(m)]
		sent.Caption = req.Message
	case *tg.InputMediaPoll:
		media = pollMedia(m)
	default:
		return nil, true, rpc("MEDIA_INVALID")
	}
	s.addFile(id, sent.Data)
	d := s.dialogs[key]
	s.nextMsg++
	msg := &tg.Message{ID: s.nextMsg, Out: true, PeerID: d.peer, Message: req.Message, Media: media, Date: int(s.f.Now.Unix())}
	if r, ok := req.ReplyTo.(*tg.InputReplyToMessage); ok {
		msg.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: r.ReplyToMsgID})
	}
	d.msgs = append(d.msgs, msg)
	s.sink[req.RandomID] = msg.ID
	if s.sentFiles == nil {
		s.sentFiles = map[int]SentFile{}
	}
	s.sentFiles[msg.ID] = sent
	if p, ok := req.Media.(*tg.InputMediaPoll); ok {
		if s.polls == nil {
			s.polls = map[int]*tg.InputMediaPoll{}
		}
		s.polls[msg.ID] = p
	}
	s.calls["send_media:"+key]++
	s.own(1, func(pts int) tg.UpdateClass { return &tg.UpdateNewMessage{Message: msg, Pts: pts, PtsCount: 1} })
	return &tg.Updates{Date: 1, Updates: []tg.UpdateClass{
		&tg.UpdateMessageID{ID: msg.ID, RandomID: req.RandomID},
		&tg.UpdateNewMessage{Message: msg, Pts: s.pts, PtsCount: 1},
	}}, true, nil
}

// FileOf is the file the account sent as message id.
func (s *Server) FileOf(id int) SentFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sentFiles[id]
}

// GiveVoice puts a voice note that says text in a chat of the list.
func (s *Server) GiveVoice(peerID int64, text string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := int64(9000 + len(s.files))
	s.addFile(id, []byte("ogg"))
	doc := &tg.Document{ID: id, AccessHash: hashOf(id), FileReference: []byte("ref"), MimeType: "audio/ogg", Size: 3,
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{Voice: true, Duration: 2}}}
	msg := s.post(peerID, &tg.Message{Media: &tg.MessageMediaDocument{Document: doc}})
	if s.voices == nil {
		s.voices = map[int]string{}
	}
	s.voices[msg] = text
	return msg
}

// SetTranscriptionTrials sets how many free transcriptions are left.
func (s *Server) SetTranscriptionTrials(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trials = n
}

// transcribe answers messages.transcribeAudio: pending at first, then the
// words.
func (s *Server) transcribe(req *tg.MessagesTranscribeAudioRequest) (*tg.MessagesTranscribedAudio, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	text, voice := s.voices[req.MsgID]
	if d, _ := s.find(req.MsgID); d == nil || d.key() != key || !voice {
		return nil, true, rpc("MSG_VOICE_MISSING")
	}
	if s.asked == nil {
		s.asked = map[int]bool{}
	}
	if !s.asked[req.MsgID] {
		if s.trials == 0 && !s.premium {
			return nil, true, tgerr.New(403, "PREMIUM_ACCOUNT_REQUIRED")
		}
		s.trials--
		s.asked[req.MsgID] = true
		return &tg.MessagesTranscribedAudio{Pending: true, TranscriptionID: int64(req.MsgID)}, true, nil
	}
	return &tg.MessagesTranscribedAudio{TranscriptionID: int64(req.MsgID), Text: text}, true, nil
}

// uploadMedia answers messages.uploadMedia: the uploaded file becomes a
// photo or document Telegram keeps, to send later.
func (s *Server) uploadMedia(req *tg.MessagesUploadMediaRequest) (tg.MessageMediaClass, bool, error) {
	if _, handled, err := s.dialogKey(req.Peer); !handled || err != nil {
		return nil, handled, err
	}
	id := int64(9000 + len(s.files))
	var sent SentFile
	var media tg.MessageMediaClass
	switch m := req.Media.(type) {
	case *tg.InputMediaUploadedPhoto:
		data, _, err := s.uploaded(m.File)
		if err != nil {
			return nil, true, err
		}
		sent = SentFile{Data: data, Photo: true, Name: "photo.jpg", MimeType: "image/jpeg"}
		media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: id, AccessHash: hashOf(id), FileReference: []byte("ref"),
			Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 100, H: 100, Size: len(data)}}}}
	case *tg.InputMediaUploadedDocument:
		data, _, err := s.uploaded(m.File)
		if err != nil {
			return nil, true, err
		}
		sent = SentFile{Data: data, MimeType: m.MimeType}
		for _, a := range m.Attributes {
			if f, ok := a.(*tg.DocumentAttributeFilename); ok {
				sent.Name = f.FileName
			}
		}
		media = &tg.MessageMediaDocument{Document: &tg.Document{ID: id, AccessHash: hashOf(id), FileReference: []byte("ref"),
			MimeType: m.MimeType, Size: int64(len(data)), Attributes: m.Attributes}}
	default:
		return nil, true, rpc("MEDIA_INVALID")
	}
	s.addFile(id, sent.Data)
	if s.stored == nil {
		s.stored = map[int64]SentFile{}
	}
	if s.keptMedia == nil {
		s.keptMedia = map[int64]tg.MessageMediaClass{}
	}
	s.stored[id], s.keptMedia[id] = sent, media
	s.calls["upload_media"]++
	return media, true, nil
}

// sendMultiMedia answers messages.sendMultiMedia with photos and documents
// uploaded before, as one album.
func (s *Server) sendMultiMedia(req *tg.MessagesSendMultiMediaRequest) (tg.UpdatesClass, bool, error) {
	key, handled, err := s.dialogKey(req.Peer)
	if !handled || err != nil {
		return nil, handled, err
	}
	for _, m := range req.MultiMedia {
		if _, used := s.sink[m.RandomID]; used {
			return nil, true, rpc("RANDOM_ID_DUPLICATE")
		}
	}
	d := s.dialogs[key]
	s.groups++
	group := int64(5000 + s.groups)
	out := &tg.Updates{Date: 1}
	for _, single := range req.MultiMedia {
		file, ok := s.stored[keptID(single.Media)]
		if !ok {
			return nil, true, rpc("MEDIA_INVALID")
		}
		file.Caption = single.Message
		s.nextMsg++
		m := &tg.Message{ID: s.nextMsg, Out: true, PeerID: d.peer, Message: single.Message, Date: int(s.f.Now.Unix())}
		m.SetGroupedID(group)
		if r, ok := req.ReplyTo.(*tg.InputReplyToMessage); ok {
			m.SetReplyTo(&tg.MessageReplyHeader{ReplyToMsgID: r.ReplyToMsgID})
		}
		d.msgs = append(d.msgs, m)
		s.sink[single.RandomID] = m.ID
		if s.sentFiles == nil {
			s.sentFiles = map[int]SentFile{}
		}
		s.sentFiles[m.ID] = file
		s.own(1, func(pts int) tg.UpdateClass { return &tg.UpdateNewMessage{Message: m, Pts: pts, PtsCount: 1} })
		out.Updates = append(out.Updates, &tg.UpdateMessageID{ID: m.ID, RandomID: single.RandomID},
			&tg.UpdateNewMessage{Message: m, Pts: s.pts, PtsCount: 1})
	}
	s.calls["album:"+key]++
	return out, true, nil
}

// GroupOf is the album a message belongs to; 0 for none.
func (s *Server) GroupOf(id int) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, i := s.find(id); d != nil {
		g, _ := d.msgs[i].GetGroupedID()
		return g
	}
	return 0
}

// keptID is the photo or document a media to send names.
func keptID(m tg.InputMediaClass) int64 {
	switch v := m.(type) {
	case *tg.InputMediaPhoto:
		if p, ok := v.ID.(*tg.InputPhoto); ok {
			return p.ID
		}
	case *tg.InputMediaDocument:
		if d, ok := v.ID.(*tg.InputDocument); ok {
			return d.ID
		}
	}
	return 0
}
