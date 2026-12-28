package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

// callbackDataLimit is Telegram's hard cap on callback_data (64 bytes).
// Exceeding it is rejected by the Bot API at send time, for that one
// button, so every payload this package produces is checked against it at
// construction rather than discovered in production.
const callbackDataLimit = 64

// Match the reviewed state across taps. Permissions are always checked independently.
func confirmationStamp(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded))[:12], nil
}

// Callback payloads carry an optional single-character scope prefix,
// separated from the payload by "|" (a byte no payload itself uses):
//
//	c<base36 chat id>|<payload>   the action targets that specific chat
//	u<base36 user id>|<payload>   only that user may use this keyboard
//
// Chat scoping is what lets one person keep admin panels for several
// different chats open in the same DM at once: each button carries the
// chat it belongs to, so a panel scrolled back to still acts on its own
// chat rather than on whatever was opened most recently. User scoping
// makes a group-chat menu personal — Telegram has no per-viewer message
// visibility, so the next best thing is a keyboard that only answers to
// the person who opened it (see scopeKeyboard).
const (
	scopeSeparator  = "|"
	scopeChatPrefix = "c"
	scopeUserPrefix = "u"
)

// A profile origin remembers navigation only. It never authorizes chat actions.
type callbackScope struct {
	origin int64
	chatID *common.ChatID
	userID *common.UserID
}

func chatScope(chatID common.ChatID) callbackScope { return callbackScope{chatID: &chatID} }
func userScope(userID common.UserID) callbackScope { return callbackScope{userID: &userID} }

func (s callbackScope) empty() bool { return s.chatID == nil && s.userID == nil && s.origin == 0 }

// prefix renders the scope's wire form, including the separator ("" when
// the scope is empty).
func (s callbackScope) prefix() string {
	switch {
	case s.origin < 0:
		return "p" + strconv.FormatInt(s.origin, 36) + scopeSeparator
	case s.chatID != nil:
		return scopeChatPrefix + strconv.FormatInt(s.chatID.Value, 36) + scopeSeparator
	case s.userID != nil:
		return scopeUserPrefix + strconv.FormatInt(s.userID.Value, 36) + scopeSeparator
	default:
		return ""
	}
}

// splitCallbackScope peels the scope prefix off data, returning the scope
// (empty if there was none) and the remaining payload. Unscoped data, from
// a screen that doesn't need scoping or from a keyboard already sitting
// in someone's chat history, passes through untouched.
func splitCallbackScope(data string) (callbackScope, string) {
	head, payload, found := strings.Cut(data, scopeSeparator)
	if !found || head == "" {
		return callbackScope{}, data
	}
	kind, raw := head[:1], head[1:]
	id, err := strconv.ParseInt(raw, 36, 64)
	if err != nil {
		return callbackScope{}, data
	}
	switch kind {
	case "p":
		if id < 0 {
			return callbackScope{origin: id}, payload
		}
		return callbackScope{}, data
	case scopeChatPrefix:
		return chatScope(common.ChatID{Value: id}), payload
	case scopeUserPrefix:
		return userScope(common.UserID{Value: id}), payload
	default:
		return callbackScope{}, data
	}
}

// A scoped action must never fall back to the last group opened in a DM.
func (s callbackScope) applyToKeyboard(kb *InlineKeyboard) (dropped int) {
	if kb == nil || s.empty() {
		return 0
	}
	prefix := s.prefix()
	for _, row := range kb.InlineKeyboard {
		for i := range row {
			btn := &row[i]
			if btn.CallbackData == nil {
				continue
			}
			if _, _, alreadyScoped := strings.Cut(*btn.CallbackData, scopeSeparator); alreadyScoped {
				continue
			}
			if s.origin != 0 {
				data := *btn.CallbackData
				switch data {
				case "d:home", "d:settings", "d:profile":
					route := dashboardRoute(strings.TrimPrefix(data, "d:"), common.ChatID{Value: s.origin})
					btn.CallbackData = &route
					continue
				}
				if !strings.HasPrefix(data, "me:") && !strings.HasPrefix(data, "prefs:") && !strings.HasPrefix(data, "idea:") {
					continue
				}
			}
			scoped := prefix + *btn.CallbackData
			if len(scoped) > callbackDataLimit {
				dropped++
				scoped = prefix + "expired"
			}
			btn.CallbackData = &scoped
		}
	}
	return dropped
}

// --- context plumbing ---

type callbackScopeKey struct{}

// withCallbackScope stamps the scope every keyboard rendered downstream
// should carry. Set once per dispatched update (see handleCallback,
// handlePrivateCallback and handleMessage), so renderers stay unaware of
// it entirely.
func withCallbackScope(ctx context.Context, scope callbackScope) context.Context {
	return context.WithValue(ctx, callbackScopeKey{}, scope)
}

func callbackScopeFrom(ctx context.Context) callbackScope {
	scope, _ := ctx.Value(callbackScopeKey{}).(callbackScope)
	return scope
}

// --- payload builders ---
//
// Ids go on the wire in their compact 32-character hex form rather than
// the 36-character dashed one: uuid.Parse accepts both, so decoding stays
// backward compatible with buttons already sent, while new buttons gain
// the four bytes that let a scope prefix fit inside the 64-byte budget.

func compactUUID(id uuid.UUID) string {
	return strings.ReplaceAll(id.String(), "-", "")
}

func cbSubscribe(eventID common.EventID) string   { return "subscribe:" + compactUUID(eventID.Value) }
func cbEventView(eventID common.EventID) string   { return "tour:m:" + compactUUID(eventID.Value) }
func cbUnsubscribe(eventID common.EventID) string { return "unsubscribe:" + compactUUID(eventID.Value) }
func cbEventTopic(eventID common.EventID) string  { return "event-topic:" + compactUUID(eventID.Value) }
func cbStatsEvent(eventID common.EventID) string  { return eventBoardRoute(eventID, 0, "rank:events:0") }

func cbModeratorRemove(userID common.UserID) string {
	return "access:remove:ask:" + strconv.FormatInt(userID.Value, 36)
}

func cbModeratorRemoveDo(userID common.UserID, expected int) string {
	return "access:remove:do:" + strconv.FormatInt(userID.Value, 36) + ":" + strconv.FormatInt(int64(expected), 16)
}

func cbManageOpen(chatID common.ChatID) string {
	return "admin:group:" + strconv.FormatInt(chatID.Value, 36)
}

// --- team-match operator appointment (see team_match.go) ---

func cbTeamMatchAdminPickChat(chatID common.ChatID) string {
	return "ops:reviewers:chat:" + strconv.FormatInt(chatID.Value, 36)
}

func cbTeamMatchAdminAppoint(chatID common.ChatID, userID common.UserID) string {
	return "ops:reviewers:appoint:" + strconv.FormatInt(chatID.Value, 36) + ":" + strconv.FormatInt(userID.Value, 36)
}

func cbTeamMatchAdminRemove(userID common.UserID) string {
	return "ops:reviewers:remove:" + strconv.FormatInt(userID.Value, 36)
}

func cbModeratorCard(userID common.UserID) string {
	return "access:card:" + strconv.FormatInt(userID.Value, 36)
}

// --- permission wizard payloads ---
//
// The same preset -> (optional manual toggle) -> confirm -> apply flow is
// shared by three purposes: editing an existing moderator's permissions
// ("e"), granting a brand-new moderator picked from the participant list
// ("a"), and building a fresh invitation link ("i", which has no target
// user yet — the acceptor supplies one at accept time). subject carries the
// target user id in base36 for "e"/"a", and is empty for "i". mask is the
// AllPermissions() bitmask (0-15), rendered as a single hex digit.

type permWizardPurpose string

const (
	permPurposeEditModerator permWizardPurpose = "e"
	permPurposeAssignNew     permWizardPurpose = "a"
	permPurposeInvitation    permWizardPurpose = "i"
)

func permMask(perms []chat.Permission) int {
	mask := 0
	for i, p := range chat.AllPermissions() {
		if chat.HasPermission(perms, p) {
			mask |= 1 << i
		}
	}
	return mask
}

func permsFromMask(mask int) []chat.Permission {
	var out []chat.Permission
	for i, p := range chat.AllPermissions() {
		if mask&(1<<i) != 0 {
			out = append(out, p)
		}
	}
	return out
}

func permWizardSubject(purpose permWizardPurpose, subject common.UserID) string {
	if purpose == permPurposeInvitation {
		return ""
	}
	return strconv.FormatInt(subject.Value, 36)
}

func cbPermStart(purpose permWizardPurpose, subject string) string {
	return "access:start:" + string(purpose) + ":" + subject
}

func cbPermPreset(purpose permWizardPurpose, subject, preset string) string {
	return "access:preset:" + string(purpose) + ":" + subject + ":" + preset
}

func cbPermToggle(purpose permWizardPurpose, subject string, mask int) string {
	return "access:select:" + string(purpose) + ":" + subject + ":" + strconv.FormatInt(int64(mask), 16)
}

func cbPermConfirm(purpose permWizardPurpose, subject string, mask int) string {
	return "access:review:" + string(purpose) + ":" + subject + ":" + strconv.FormatInt(int64(mask), 16)
}

func cbPermApply(purpose permWizardPurpose, subject string, mask int) string {
	return "access:apply:" + string(purpose) + ":" + subject + ":" + strconv.FormatInt(int64(mask), 16)
}

// parsePermWizardData splits a "<purpose>:<subject>:<rest...>" payload (the
// part after one of the moderators:perm* prefixes above) into its purpose,
// subject (empty for an invitation) and remaining fields.
func parsePermWizardData(data string) (purpose permWizardPurpose, subject string, rest []string, ok bool) {
	parts := strings.Split(data, ":")
	if len(parts) < 2 {
		return "", "", nil, false
	}
	p := permWizardPurpose(parts[0])
	if p != permPurposeEditModerator && p != permPurposeAssignNew && p != permPurposeInvitation {
		return "", "", nil, false
	}
	subject = parts[1]
	if p == permPurposeInvitation {
		return p, subject, parts[2:], subject == ""
	}
	raw, page, hasPage := strings.Cut(subject, ".")
	id, err := strconv.ParseInt(raw, 36, 64)
	if err != nil || id <= 0 {
		return "", "", nil, false
	}
	if hasPage {
		if _, err := strconv.ParseUint(page, 36, 20); p != permPurposeAssignNew || err != nil {
			return "", "", nil, false
		}
	}
	return p, subject, parts[2:], true
}

func parsePermMask(raw string) (int, bool) {
	v, err := strconv.ParseInt(raw, 16, 64)
	if err != nil || v < 0 || v > 15 {
		return 0, false
	}
	return int(v), true
}

func cbModeratorPick(page int) string {
	return "access:pick:" + strconv.Itoa(page)
}

func cbInvitationRevokeAsk(token string) string {
	return "access:revoke:ask:" + token
}

func cbInvitationRevokeDo(token string) string {
	return "access:revoke:do:" + token
}

func cbInvitationAccept(token string) string {
	return "invite:accept:" + token
}

func cbInvitationDecline(token string) string {
	return "invite:decline:" + token
}
