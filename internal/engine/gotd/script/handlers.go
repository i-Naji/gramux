package script

import (
	"sync"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// handler answers one kind of request. handled false passes the request to
// the next handler of its kind, and in the end to the research channels.
type handler func(s *Server, in bin.Encoder) (out bin.Encoder, handled bool, err error)

type typed interface {
	bin.Encoder
	TypeID() uint32
}

// on registers f for the requests of type T.
func on[T typed](table map[uint32][]handler, f func(s *Server, req T) (bin.Encoder, bool, error)) {
	var zero T
	id := zero.TypeID()
	table[id] = append(table[id], func(s *Server, in bin.Encoder) (bin.Encoder, bool, error) { return f(s, in.(T)) })
}

// always wraps a handler that answers every request of its kind.
func always[T typed, R bin.Encoder](f func(s *Server, req T) R) func(*Server, T) (bin.Encoder, bool, error) {
	return func(s *Server, req T) (bin.Encoder, bool, error) { return f(s, req), true, nil }
}

// maybe wraps a handler that may pass a request on.
func maybe[T typed, R bin.Encoder](f func(s *Server, req T) (R, bool, error)) func(*Server, T) (bin.Encoder, bool, error) {
	return func(s *Server, req T) (bin.Encoder, bool, error) {
		res, handled, err := f(s, req)
		return res, handled, err
	}
}

// done answers true for a handler that answers with a bool.
func done[T typed](f func(s *Server, req T) (bool, error)) func(*Server, T) (bin.Encoder, bool, error) {
	return func(s *Server, req T) (bin.Encoder, bool, error) {
		handled, err := f(s, req)
		return &tg.BoolTrue{}, handled, err
	}
}

var (
	tableOnce sync.Once
	table     map[uint32][]handler
)

// handlers is the dispatch table of the scripted server, by request type.
func handlers() map[uint32][]handler {
	tableOnce.Do(func() {
		t := map[uint32][]handler{}
		// The chat list and the account's updates.
		on(t, always((*Server).difference))
		on(t, func(s *Server, req *tg.UpdatesGetStateRequest) (bin.Encoder, bool, error) {
			return &tg.UpdatesState{Pts: s.pts, Date: 1}, true, nil
		})
		on(t, func(s *Server, req *tg.MessagesGetDialogsRequest) (bin.Encoder, bool, error) {
			res, err := s.getDialogs(req)
			return res, true, err
		})
		on(t, func(s *Server, req *tg.MessagesGetPeerDialogsRequest) (bin.Encoder, bool, error) {
			res, err := s.getPeerDialogs(req)
			return res, true, err
		})
		on(t, func(s *Server, req *tg.UpdatesGetChannelDifferenceRequest) (bin.Encoder, bool, error) {
			res, listed := s.channelDifference(req)
			return res, listed, nil
		})
		// Reading.
		on(t, maybe((*Server).dialogHistory))
		on(t, maybe((*Server).dialogSearch))
		on(t, always((*Server).searchGlobal))
		on(t, func(s *Server, req *tg.MessagesGetMessagesRequest) (bin.Encoder, bool, error) {
			res, found := s.dialogMessages(req)
			return res, found, nil
		})
		on(t, maybe((*Server).channelMessages))
		on(t, maybe((*Server).readHistory))
		on(t, done((*Server).channelReadHistory))
		on(t, done((*Server).markDialogUnread))
		on(t, maybe((*Server).exportLink))
		// Sending and changing messages.
		on(t, maybe((*Server).dialogSend))
		on(t, maybe((*Server).editMessage))
		on(t, always((*Server).deleteMessages))
		on(t, maybe((*Server).channelDelete))
		on(t, maybe((*Server).forwardMessages))
		on(t, maybe((*Server).sendReaction))
		on(t, maybe((*Server).pin))
		on(t, maybe((*Server).vote))
		// Files.
		on(t, func(s *Server, req *tg.UploadGetFileRequest) (bin.Encoder, bool, error) {
			res, err := s.getFile(req)
			if err != nil {
				return nil, true, err
			}
			// A part takes a moment to arrive, outside the server's lock,
			// so parts asked for together are seen together.
			s.mu.Unlock()
			s.partWait()
			s.mu.Lock()
			return res, true, nil
		})
		on(t, func(s *Server, req *tg.UploadSaveFilePartRequest) (bin.Encoder, bool, error) {
			s.savePart(req.FileID, req.FilePart, req.Bytes)
			return &tg.BoolTrue{}, true, nil
		})
		on(t, func(s *Server, req *tg.UploadSaveBigFilePartRequest) (bin.Encoder, bool, error) {
			s.savePart(req.FileID, req.FilePart, req.Bytes)
			return &tg.BoolTrue{}, true, nil
		})
		on(t, maybe((*Server).sendMedia))
		on(t, maybe((*Server).uploadMedia))
		on(t, maybe((*Server).sendMultiMedia))
		on(t, maybe((*Server).transcribe))
		// The account, its contacts and its chats' places.
		on(t, func(s *Server, req *tg.UsersGetUsersRequest) (bin.Encoder, bool, error) {
			if len(req.ID) != 1 {
				return nil, false, nil
			}
			if _, self := req.ID[0].(*tg.InputUserSelf); !self {
				return nil, false, nil
			}
			s.calls["get_self"]++
			return &tg.UserClassVector{Elems: []tg.UserClass{&tg.User{Self: true, ID: 1, FirstName: "Me", Premium: s.premium}}}, true, nil
		})
		on(t, func(s *Server, _ *tg.ContactsGetContactsRequest) (bin.Encoder, bool, error) {
			return s.contacts(), true, nil
		})
		on(t, always((*Server).contactsSearch))
		on(t, func(s *Server, req *tg.ContactsResolveUsernameRequest) (bin.Encoder, bool, error) {
			res, ok := s.resolveDialog(req.Username)
			if ok {
				s.calls["resolve_dialog"]++
			}
			return res, ok, nil
		})
		on(t, organizer[*tg.FoldersEditPeerFoldersRequest])
		on(t, organizer[*tg.MessagesToggleDialogPinRequest])
		on(t, organizer[*tg.AccountUpdateNotifySettingsRequest])
		on(t, organizer[*tg.ChannelsLeaveChannelRequest])
		on(t, organizer[*tg.MessagesDeleteChatUserRequest])
		table = t
	})
	return table
}

// organizer passes a request that changes a chat's place to organize.
func organizer[T typed](s *Server, req T) (bin.Encoder, bool, error) {
	res, handled, err := s.organize(req)
	if res == nil && handled && err == nil {
		return &tg.BoolTrue{}, true, nil
	}
	return res, handled, err
}

// Answer makes the server answer every request of type T with f, in place
// of its own script. f may check the request.
func Answer[T typed, R bin.Encoder](s *Server, f func(req T) (R, error)) {
	var zero T
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answers == nil {
		s.answers = map[uint32]handler{}
	}
	s.answers[zero.TypeID()] = func(_ *Server, in bin.Encoder) (bin.Encoder, bool, error) {
		res, err := f(in.(T))
		return res, true, err
	}
}

// Refusal is Telegram's answer of a code and a type, such as 400 and
// "MSG_ID_INVALID".
func Refusal(code int, kind string) error { return tgerr.New(code, kind) }
