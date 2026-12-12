package gotd_test

import (
	"errors"
	"maps"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func TestTelegramIsNotAskedForAGroupOperationOnAPerson(t *testing.T) {
	l, srv := listedLane(t)
	before := srv.Calls()
	for _, name := range []string{"edit", "members", "invite_create", "invites", "invite_revoke", "join_requests", "join_approve", "join_decline",
		"ban", "unban", "kick", "promote", "demote", "slow_mode", "admin_log", "boosts", "topic_create", "topic_edit", "topic_close", "topic_reopen"} {
		op := engine.AdminOp{Op: name, Chat: "user:501", User: "user:502", Title: "x", TopicID: 5}
		if _, err := l.Engine.Admin(ctx, t1, op); !errors.Is(err, engine.ErrRejected) {
			t.Errorf("%s on a person: %v", name, err)
		}
	}
	if after := srv.Calls(); !maps.Equal(before, after) {
		t.Errorf("calls before %v, after %v", before, after)
	}
}

// A topic asked for again under its identifier after a lost answer exists:
// Telegram refuses the copy, not the topic.
func TestATopicCreatedTwiceUnderOneIdentifierIsADuplicate(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(*tg.MessagesCreateForumTopicRequest) (*tg.Updates, error) {
		return nil, script.Refusal(400, "RANDOM_ID_DUPLICATE")
	})
	if _, err := l.Engine.Admin(ctx, t1, engine.AdminOp{Op: "topic_create", Chat: "channel:701", Title: "x"}); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("topic: %v", err)
	}
}
