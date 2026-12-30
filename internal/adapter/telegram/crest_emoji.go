package telegram

import (
	"context"
	"errors"
	"sync"
	"unicode/utf16"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// Team crests as custom emoji.
//
// A custom emoji in a message is a placeholder emoji plus a pointer that
// says "draw this one instead". Clients that can't draw it — a viewer
// without Premium, a forwarded copy — show the placeholder, so the
// placeholder is the team's country flag: the worst case is exactly what
// the chat showed before.

// EmojiSetAPI lets the emoji sync talk to Telegram without the app package
// importing this one.
type EmojiSetAPI struct {
	Client      *Client
	OwnerUserID int64
}

func (a EmojiSetAPI) CreateSet(ctx context.Context, name, title string, png []byte, fallback string) error {
	return a.Client.CreateCustomEmojiSet(ctx, a.OwnerUserID, name, title, png, fallback)
}

func (a EmojiSetAPI) AddToSet(ctx context.Context, name string, png []byte, fallback string) error {
	return a.Client.AddCustomEmojiToSet(ctx, a.OwnerUserID, name, png, fallback)
}

func (a EmojiSetAPI) EmojiIDs(ctx context.Context, name string) ([]string, error) {
	set, err := a.Client.GetStickerSet(ctx, name)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(set.Stickers))
	for _, s := range set.Stickers {
		if s.CustomEmojiID != "" {
			ids = append(ids, s.CustomEmojiID)
		}
	}
	return ids, nil
}

func (EmojiSetAPI) SetFull(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.IsStickerSetFull()
}

// CrestEmojis is the table of team emoji ids, held in memory: it is a few
// hundred small rows read on every message, and rewritten only when a pass
// of the emoji sync creates something. A nil *CrestEmojis is valid and means
// "no crests" — every name then comes out with its flag, as before.
type CrestEmojis struct {
	mu  sync.RWMutex
	ids map[common.TeamID]string
}

func NewCrestEmojis() *CrestEmojis { return &CrestEmojis{} }

// Set replaces the table.
func (c *CrestEmojis) Set(ids map[common.TeamID]string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.ids = ids
	c.mu.Unlock()
}

func (c *CrestEmojis) id(team *competition.Team) string {
	if c == nil || team == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ids[team.ID]
}

// crestName is a team's display name together with what has to travel with
// it for the crest to be drawn.
type crestName struct {
	// Text is the name as plain text. When EmojiID is set it begins with
	// Placeholder.
	Text        string
	EmojiID     string
	Placeholder string
}

// name labels a team: crest emoji when it has one, its flag when it doesn't,
// the bare name when it has neither. preferHLTV picks which source's country
// the flag comes from; see Team.LocationFor.
func (c *CrestEmojis) name(team *competition.Team, name string, preferHLTV bool) crestName {
	id := c.id(team)
	if id == "" {
		return crestName{Text: teamNameWithFlag(team, name, preferHLTV)}
	}
	placeholder := countryFlag(team.LocationFor(preferHLTV))
	if placeholder == "" {
		placeholder = "🔹"
	}
	return crestName{Text: placeholder + " " + name, EmojiID: id, Placeholder: placeholder}
}

// HTML renders the name for a parse_mode=HTML message.
func (n crestName) HTML() string {
	if n.EmojiID == "" {
		return escapeHTML(n.Text)
	}
	return `<tg-emoji emoji-id="` + escapeHTML(n.EmojiID) + `">` + escapeHTML(n.Placeholder) + `</tg-emoji>` +
		escapeHTML(n.Text[len(n.Placeholder):])
}

// pollEntity is a message entity as sendPoll takes it. Only custom emoji are
// allowed in a poll question.
type pollEntity struct {
	Type          string `json:"type"`
	Offset        int    `json:"offset"`
	Length        int    `json:"length"`
	CustomEmojiID string `json:"custom_emoji_id"`
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// composePollQuestionEmoji is composePollQuestion with the crests attached:
// the question text, plus an entity for each name that has an emoji. Offsets
// are in UTF-16 units, as Telegram counts them, and an entity cut off by the
// length limit is dropped rather than sent broken.
func composePollQuestionEmoji(first, second crestName, firstRecord, secondRecord string) (string, []pollEntity) {
	const separator = " · "
	left := first.Text
	if firstRecord != "" {
		left += " (" + firstRecord + ")"
	}
	right := second.Text
	if secondRecord != "" {
		right += " (" + secondRecord + ")"
	}
	question := truncate(left+separator+right, telegramPollQuestionLimit)
	limit := utf16Len(question)

	var entities []pollEntity
	add := func(n crestName, offset int) {
		length := utf16Len(n.Placeholder)
		if n.EmojiID != "" && offset+length <= limit {
			entities = append(entities, pollEntity{Type: "custom_emoji", Offset: offset, Length: length, CustomEmojiID: n.EmojiID})
		}
	}
	add(first, 0)
	add(second, utf16Len(left+separator))
	return question, entities
}
