package telegram

// Update DTOs — the subset of Telegram's webhook update JSON this bot uses.

type Update struct {
	PreCheckoutQuery *PreCheckoutQuery  `json:"pre_checkout_query"`
	UpdateID         int64              `json:"update_id"`
	Message          *Message           `json:"message"`
	CallbackQuery    *CallbackQuery     `json:"callback_query"`
	PollAnswer       *PollAnswer        `json:"poll_answer"`
	MyChatMember     *ChatMemberUpdated `json:"my_chat_member"`
}

// ChatMemberUpdated is "my_chat_member": the bot's own membership status
// changed in a chat — added, removed (kicked/left), or promoted/demoted.
// Telegram's own doc for this field is explicit that it's always about the
// bot itself ("The bot's chat member status was updated in a chat"), as
// opposed to the separate "chat_member" update (about arbitrary members,
// not subscribed to here) — so no identity check against getMe is needed.
type ChatMemberUpdated struct {
	Chat          Chat       `json:"chat"`
	NewChatMember ChatMember `json:"new_chat_member"`
}

// ChatMember here is only the one field this bot needs from it: Status is
// one of "creator", "administrator", "member", "restricted", "left",
// "kicked".
type ChatMember struct {
	Status string `json:"status"`
}

type Message struct {
	SuccessfulPayment *SuccessfulPayment `json:"successful_payment"`
	MessageID         int64              `json:"message_id"`
	Chat              Chat               `json:"chat"`
	From              *User              `json:"from"`
	Text              *string            `json:"text"`
	MessageThreadID   *int64             `json:"message_thread_id"`
	ReplyToMessage    *Message           `json:"reply_to_message"`
	// MigrateToChatID is set on the service message Telegram sends to a
	// basic group the moment it's upgraded to a supergroup — the group's
	// permanent new id. See handleMessage's handling of it: without this,
	// the bot would start a second, parallel history under the new id
	// instead of continuing the same chat's.
	MigrateToChatID *int64 `json:"migrate_to_chat_id"`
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
	PollID    string `json:"poll_id"`
	User      User   `json:"user"`
	OptionIDs []int  `json:"option_ids"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    *string  `json:"data"`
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
