package telegram

import (
	"encoding/json"
	"time"
)

// Update DTOs — the subset of Telegram's webhook update JSON this bot uses.

type Update struct {
	WidgetQuery       *WidgetQuery       `json:"widget_query"`
	SharedWidgetQuery *WidgetQuery       `json:"shared_widget_query"`
	Poll              *ElectionPoll      `json:"poll"`
	PreCheckoutQuery  *PreCheckoutQuery  `json:"pre_checkout_query"`
	UpdateID          int64              `json:"update_id"`
	Message           *Message           `json:"message"`
	CallbackQuery     *CallbackQuery     `json:"callback_query"`
	PollAnswer        *PollAnswer        `json:"poll_answer"`
	MyChatMember      *ChatMemberUpdated `json:"my_chat_member"`
}

// ChatMemberUpdated describes the bot's own membership transition.
type ChatMemberUpdated struct {
	Chat          Chat       `json:"chat"`
	OldChatMember ChatMember `json:"old_chat_member"`
	NewChatMember ChatMember `json:"new_chat_member"`
}

// Restricted members need IsMember to tell presence from removal.
type ChatMember struct {
	Status   string `json:"status"`
	IsMember bool   `json:"is_member"`
}

type Message struct {
	ReplyMarkup        *InlineKeyboard    `json:"reply_markup,omitempty"`
	ForwardOrigin      *struct{}          `json:"forward_origin"`
	Poll               *ElectionPoll      `json:"poll"`
	Date               int64              `json:"date"`
	Photo              json.RawMessage    `json:"photo"`
	Animation          json.RawMessage    `json:"animation"`
	Widget             json.RawMessage    `json:"widget"`
	EphemeralMessageID *int64             `json:"ephemeral_message_id"`
	ReceiverUser       *User              `json:"receiver_user"`
	SuccessfulPayment  *SuccessfulPayment `json:"successful_payment"`
	MessageID          int64              `json:"message_id"`
	Chat               Chat               `json:"chat"`
	From               *User              `json:"from"`
	Text               *string            `json:"text"`
	MessageThreadID    *int64             `json:"message_thread_id"`
	ReplyToMessage     *Message           `json:"reply_to_message"`
	// MigrateToChatID is set on the service message Telegram sends to a
	// basic group the moment it's upgraded to a supergroup — the group's
	// permanent new id. See handleMessage's handling of it: without this,
	// the bot would start a second, parallel history under the new id
	// instead of continuing the same chat's.
	MigrateToChatID *int64 `json:"migrate_to_chat_id"`
}

func (m Message) inGroupTopic(chatID int64, topic *int64) bool {
	if m.Chat.ID != chatID || !isGroupChat(m.Chat) {
		return false
	}
	if topic == nil || m.MessageThreadID == nil {
		return topic == m.MessageThreadID
	}
	return *topic == *m.MessageThreadID
}

type Chat struct {
	ID    int64   `json:"id"`
	Type  string  `json:"type"`
	Title *string `json:"title"`
}

type User struct {
	ID        int64   `json:"id"`
	Username  *string `json:"username"`
	FirstName string  `json:"first_name"`
	LastName  *string `json:"last_name"`
	// LanguageCode is the IETF tag from the user's own Telegram client
	// ("en", "ru-RU", ...) — used once, on first contact, to pick their
	// private-chat language before they've chosen one explicitly.
	LanguageCode *string `json:"language_code"`
}

func (u User) DisplayName() string {
	if u.LastName != nil && *u.LastName != "" {
		return u.FirstName + " " + *u.LastName
	}
	return u.FirstName
}

type PollAnswer struct {
	OptionPersistentIDs []string `json:"option_persistent_ids"`
	PollID              string   `json:"poll_id"`
	User                User     `json:"user"`
	OptionIDs           []int    `json:"option_ids"`
}

type CallbackQuery struct {
	oddsLease  *oddsVoteLease
	receivedAt time.Time
	ID         string   `json:"id"`
	From       User     `json:"from"`
	Message    *Message `json:"message"`
	Data       *string  `json:"data"`
}

type PreCheckoutQuery struct {
	ID             string `json:"id"`
	From           User   `json:"from"`
	Currency       string `json:"currency"`
	TotalAmount    int    `json:"total_amount"`
	InvoicePayload string `json:"invoice_payload"`
}
type SuccessfulPayment struct {
	Currency                string `json:"currency"`
	TotalAmount             int    `json:"total_amount"`
	InvoicePayload          string `json:"invoice_payload"`
	TelegramPaymentChargeID string `json:"telegram_payment_charge_id"`
}
