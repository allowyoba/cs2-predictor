package telegram

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type pointsOverrides interface {
	PointsOverrides(context.Context, common.ChatID, common.EventID) (map[competition.GameCode]competition.PointsMode, competition.PointsMode, error)
	SetPointsOverride(context.Context, common.ChatID, competition.GameCode, common.EventID, competition.PointsMode) (bool, error)
}

var scoringModes = []competition.PointsMode{competition.PointsCurrent, competition.PointsDistance, competition.PointsExact, competition.PointsSeries}

func eventPointsRoute(id common.EventID, page int) string {
	return "cfg:pts:" + base64.RawURLEncoding.EncodeToString(id.Value[:]) + "." + strconv.FormatInt(int64(page), 36)
}

func (h *UpdateHandler) overrideRows(ctx context.Context, s chat.Settings) ([][]InlineButton, error) {
	repo, ok := h.Chats.(pointsOverrides)
	if !ok || len(s.EnabledGames) == 0 {
		return nil, nil
	}
	games, _, err := repo.PointsOverrides(ctx, s.ChatID, common.EventID{})
	if err != nil {
		return nil, err
	}
	var rows [][]InlineButton
	for _, g := range competition.Games {
		if !s.GameEnabled(g) {
			continue
		}
		label := h.Texts.Get("settings.points_group", s.Locale)
		if mode := games[g]; mode.Valid() {
			label = h.pointsModeLabel(mode, s.Locale)
		}
		rows = append(rows, []InlineButton{button(h.Texts.Get(gameShortLabelKey(g), s.Locale)+" · "+label, "cfg:pts:"+string(g))})
	}
	return rows, nil
}

type pointsTarget struct {
	game       competition.GameCode
	event      common.EventID
	name, back string
}

func (h *UpdateHandler) resolvePointsTarget(ctx context.Context, s chat.Settings, key string) (pointsTarget, error) {
	invalid := newValidationError("invalid scoring scope")
	game := competition.GameCode(key)
	if (game == competition.GameCS2 || game == competition.GameDota2) && s.GameEnabled(game) {
		return pointsTarget{game: game, name: h.Texts.Get(gameLabelKey(game), s.Locale), back: "cfg:scoring"}, nil
	}
	id, page, ok := parsePointsEvent(key)
	if !ok {
		return pointsTarget{}, invalid
	}
	e, err := h.Catalog.FindEvent(ctx, id)
	if err != nil {
		return pointsTarget{}, err
	}
	if e == nil || !e.IsSubscribable(h.Clock.Now()) || !s.GameEnabled(e.Game) {
		return pointsTarget{}, invalid
	}
	active, err := h.pointsSubscription(ctx, s.ChatID, id)
	if err != nil {
		return pointsTarget{}, err
	}
	if !active {
		return pointsTarget{}, invalid
	}
	return pointsTarget{game: e.Game, event: id, name: truncate(e.Name, 64), back: tournamentDetailsRoute(id, true, page)}, nil
}

func routePointsOverride(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	repo, ok := h.Chats.(pointsOverrides)
	if !ok || target.chatID.Value <= 0 || s.ChatID.Value >= 0 {
		return false, newValidationError("group settings require private chat")
	}
	key, action, write := strings.Cut(strings.TrimPrefix(data, "cfg:pts:"), ":")
	scope, err := h.resolvePointsTarget(ctx, s, key)
	if err != nil {
		return false, err
	}
	if write {
		mode := competition.PointsMode(action)
		if action == "reset" {
			mode = ""
		} else if !mode.Valid() {
			return false, newValidationError("invalid points override")
		}
		changed, err := repo.SetPointsOverride(ctx, s.ChatID, scope.game, scope.event, mode)
		if err != nil {
			return false, err
		}
		if changed {
			label := h.pointsModeLabel(mode, s.Locale)
			if mode == "" {
				label = h.Texts.Get("settings.points_reset", s.Locale)
			}
			h.logAdminAction(ctx, s.ChatID, &cb.From, "scoring", scope.name+" · "+label)
		}
	}
	games, mode, err := repo.PointsOverrides(ctx, s.ChatID, scope.event)
	if err != nil {
		return false, err
	}
	parent := s.PointsMode
	if scope.event.Value == uuid.Nil {
		mode = games[scope.game]
	} else if games[scope.game].Valid() {
		parent = games[scope.game]
	}
	prefix := "cfg:pts:" + key + ":"
	inherited := h.Texts.Get("settings.points_inherit", s.Locale, h.pointsModeLabel(parent, s.Locale))
	rows := [][]InlineButton{{button(statsFilterLabel(mode == "", inherited), prefix+"reset")}}
	for _, m := range scoringModes {
		rows = append(rows, []InlineButton{button(statsFilterLabel(mode == m, h.pointsModeLabel(m, s.Locale)), prefix+string(m))})
	}
	rows = append(rows, []InlineButton{h.backButton(s.Locale, scope.back)})
	text := bold(escapeHTML(scope.name)) + "\n" + h.Texts.Get("settings.scoring_help", s.Locale)
	return false, h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) pointsSubscription(ctx context.Context, id common.ChatID, event common.EventID) (bool, error) {
	subs, err := h.Subscriptions.Subscriptions(ctx, id)
	if err != nil {
		return false, err
	}
	for _, sub := range subs {
		if sub.EventID == event && sub.Active {
			return true, nil
		}
	}
	return false, nil
}

func (h *UpdateHandler) eventScaleRows(ctx context.Context, s chat.Settings, event *competition.Event, page int, allowed bool) ([][]InlineButton, error) {
	repo, ok := h.Chats.(pointsOverrides)
	if !ok || !allowed || !s.GameEnabled(event.Game) || !event.IsSubscribable(h.Clock.Now()) {
		return nil, nil
	}
	active, err := h.pointsSubscription(ctx, s.ChatID, event.ID)
	if err != nil || !active {
		return nil, err
	}
	games, mode, err := repo.PointsOverrides(ctx, s.ChatID, event.ID)
	if err != nil {
		return nil, err
	}
	if !mode.Valid() {
		mode = games[event.Game]
	}
	if !mode.Valid() {
		mode = s.PointsMode
	}
	label := h.Texts.Get("settings.scoring", s.Locale, h.pointsModeLabel(mode, s.Locale))
	return [][]InlineButton{{button(label, eventPointsRoute(event.ID, page))}}, nil
}

func parsePointsEvent(key string) (common.EventID, int, bool) {
	encoded, num, ok := strings.Cut(key, ".")
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	page, parseErr := strconv.ParseUint(num, 36, 31)
	if !ok || err != nil || len(raw) != 16 || parseErr != nil {
		return common.EventID{}, 0, false
	}
	id := common.EventID{Value: uuid.UUID(raw)}
	if id.Value == uuid.Nil || eventPointsRoute(id, int(page)) != "cfg:pts:"+key {
		return common.EventID{}, 0, false
	}
	return id, int(page), true
}
