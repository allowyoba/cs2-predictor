package telegram

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

func routeTournamentList(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	managed := strings.HasPrefix(data, "tour:list") && cb.Message.Chat.Type == "private"
	prefix := ternary(strings.HasPrefix(data, "tour:list"), "tour:list:", "tour:read:")
	return false, h.subscribedEventsPage(ctx, target, s, managed, parseBrowsePage(data, prefix))
}

func tournamentDetailsRoute(id common.EventID, managed bool, page int) string {
	data := ternary(managed, "tour:m:", "tour:v:") + compactUUID(id.Value)
	if page > 0 {
		data += ":" + strconv.FormatInt(int64(page), 36)
	}
	return data
}

// Compact the event UUID so both page numbers fit alongside scope and sort.
func eventBoardRoute(id common.EventID, page int, back string) string {
	if n := parseBrowsePage(back, "rank:events:"); strings.HasPrefix(back, "rank:events:") && n > 0 {
		return fmt.Sprintf("rank:p:e:%s:%d:!l%s", base64.RawURLEncoding.EncodeToString(id.Value[:]), page, strconv.FormatInt(int64(n), 36))
	}
	for _, mode := range []string{"m", "v"} {
		prefix := "tour:" + mode + ":" + compactUUID(id.Value)
		if back == prefix || strings.HasPrefix(back, prefix+":") {
			source := strings.TrimPrefix(strings.TrimPrefix(back, prefix), ":")
			if source == "" {
				source = "0"
			}
			return fmt.Sprintf("rank:p:e:%s:%d:!%s%s", base64.RawURLEncoding.EncodeToString(id.Value[:]), page, mode, source)
		}
	}
	return fmt.Sprintf("rank:p:e:%s:%d", compactUUID(id.Value), page)
}

func parseEventBoard(parts []string) (common.EventID, int, string, error) {
	invalid := newValidationError("invalid event leaderboard page")
	if len(parts) != 5 && len(parts) != 6 {
		return common.EventID{}, 0, "", invalid
	}
	page, err := strconv.Atoi(parts[4])
	if err != nil || page < 0 {
		return common.EventID{}, 0, "", invalid
	}
	if len(parts) == 5 {
		id, err := uuid.Parse(parts[3])
		if err != nil {
			return common.EventID{}, 0, "", invalid
		}
		return common.EventID{Value: id}, page, "rank:events:0", nil
	}
	token := parts[5]
	if !strings.HasPrefix(token, "!m") && !strings.HasPrefix(token, "!v") && !strings.HasPrefix(token, "!l") {
		return common.EventID{}, 0, "", invalid
	}
	source, err := strconv.ParseUint(token[2:], 36, 31)
	raw, decodeErr := base64.RawURLEncoding.Strict().DecodeString(parts[3])
	if err != nil || decodeErr != nil || len(raw) != 16 {
		return common.EventID{}, 0, "", invalid
	}
	id := common.EventID{Value: uuid.UUID(raw)}
	if token[1] == 'l' {
		return id, page, "rank:events:" + strconv.Itoa(int(source)), nil
	}
	return id, page, tournamentDetailsRoute(id, token[1] == 'm', int(source)), nil
}

func (h *UpdateHandler) tournamentControls(ctx context.Context, target replyTarget, id common.ChatID, managed bool) (panelControls, error) {
	if !managed || target.chatID.Value <= 0 {
		return panelControls{}, nil
	}
	return h.visibleControls(ctx, target, id)
}

func (h *UpdateHandler) emptyTournamentActions(s chat.Settings, controls panelControls) [][]InlineButton {
	if len(s.EnabledGames) > 0 {
		return [][]InlineButton{{button(h.Texts.Get("events.add", s.Locale), "tour:add")}}
	}
	if controls.settings {
		return [][]InlineButton{{button(h.Texts.Get("settings.games", s.Locale), "cfg:games")}}
	}
	return nil
}
