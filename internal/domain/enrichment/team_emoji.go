package enrichment

import (
	"context"

	"cybersport-predictor/internal/platform/common"
)

// A team crest as a Telegram custom emoji.
//
// A chat message can't carry an image inline, but it can carry a custom
// emoji, and a custom emoji can be any small picture. So each crest the bot
// has already mirrored is also uploaded once into an emoji set, and the id
// Telegram hands back is what a message cites in place of the country flag.

// TeamEmoji is one crest uploaded as an emoji.
type TeamEmoji struct {
	TeamID common.TeamID
	// Source and LogoDigest name the cached crest this was made from.
	Source     Source
	LogoDigest string
	StickerSet string
	// CustomEmojiID is empty when the crest couldn't be made into an emoji;
	// see the migration for why that is stored rather than skipped.
	CustomEmojiID string
}

// TeamEmojiNeed is a cached crest with no emoji, or with an emoji made from
// a crest that has since changed.
type TeamEmojiNeed struct {
	TeamID      common.TeamID
	Source      Source
	LogoDigest  string
	ContentType string
	Bytes       []byte
	// Country is the team's ISO country code when known. It picks the emoji
	// that stands in where the custom one can't be shown, so a viewer
	// without it sees the flag they saw before.
	Country string
}

// TeamEmojiStore keeps the uploaded emoji.
type TeamEmojiStore interface {
	// PendingEmoji lists crests that need an emoji, newest teams first, at
	// most limit of them. One crest per team: the provider's, or HLTV's
	// when the provider published none.
	PendingEmoji(ctx context.Context, limit int) ([]TeamEmojiNeed, error)
	// SaveEmoji stores or replaces one team's emoji.
	SaveEmoji(ctx context.Context, emoji TeamEmoji) error
	// LatestSet names the set new emoji go into and how many it holds, or
	// "" when there is none yet.
	LatestSet(ctx context.Context) (name string, size int, err error)
	// EmojiIDs returns the usable emoji id of every team that has one.
	EmojiIDs(ctx context.Context) (map[common.TeamID]string, error)
}

// EmojiSets is the Telegram side: upload a picture, learn its id.
type EmojiSets interface {
	CreateSet(ctx context.Context, name, title string, png []byte, fallback string) error
	AddToSet(ctx context.Context, name string, png []byte, fallback string) error
	// EmojiIDs lists the set's emoji ids in the order they were added.
	EmojiIDs(ctx context.Context, name string) ([]string, error)
	// SetFull reports whether err is Telegram refusing to grow a full set.
	SetFull(err error) bool
}
