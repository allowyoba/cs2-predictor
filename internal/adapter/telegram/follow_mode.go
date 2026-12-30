package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type followSelection struct {
	kind   subscription.TargetKind
	id     uuid.UUID
	page   int
	browse bool
}

func followPage(data string, page int) string {
	if page == 0 {
		return data
	}
	return data + ":" + strconv.FormatInt(int64(page), 36)
}

func (f followSelection) route(action string) string {
	if f.browse && (action == "m" || action == "o" || action == "-") {
		action += "b"
	}
	return followPage("fl:"+action+":"+followKindToken(f.kind)+":"+compactUUID(f.id), f.page)
}

func parseFollow(data string) (followSelection, string, error) {
	var f followSelection
	parts := strings.Split(data, ":")
	invalid := newValidationError("invalid follow selection")
	if len(parts) < 4 || len(parts) > 5 || parts[0] != "fl" {
		return f, "", invalid
	}
	switch parts[2] {
	case "T":
		f.kind = subscription.TargetTeam
	case "P":
		f.kind = subscription.TargetPlayer
	default:
		return f, "", invalid
	}
	id, err := uuid.Parse(parts[3])
	if err != nil || id == uuid.Nil {
		return f, "", invalid
	}
	f.id = id
	if len(parts) == 5 {
		page, err := strconv.ParseUint(parts[4], 36, 20)
		if err != nil {
			return f, "", invalid
		}
		f.page = int(page)
	}
	action := parts[1]
	switch action {
	case "v", "+":
		f.browse = true
	case "mb", "ob", "-b":
		f.browse = true
		action = action[:1]
	}
	return f, action, nil
}

func (h *UpdateHandler) followAction(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	if h.Targets == nil {
		return false, h.refuse(ctx, target, s.Locale, "admin:targets")
	}
	if data == "fl:mine" || strings.HasPrefix(data, "fl:mine:") {
		return false, h.targetsMine(ctx, target, s, parseBrowsePage(data, "fl:mine:"))
	}
	f, action, err := parseFollow(data)
	if err != nil {
		return false, err
	}
	switch action {
	case "v", "i":
		return false, h.followDetail(ctx, target, s, f)
	case "+", "-":
		return false, h.changeFollow(ctx, cb, target, s, f, action == "+")
	case "m", "o":
		return false, h.setFollowMode(ctx, cb, target, s, f, action == "m")
	default:
		return false, newValidationError("invalid follow action")
	}
}

func (h *UpdateHandler) currentFollow(ctx context.Context, id common.ChatID, f followSelection) (*subscription.TargetSubscription, error) {
	list, err := h.Targets.TargetSubscriptions(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, sub := range list {
		if sub.Active && sub.Kind == f.kind && sub.TargetID == f.id.String() {
			return &sub, nil
		}
	}
	return nil, nil
}

func (h *UpdateHandler) followName(ctx context.Context, s chat.Settings, f followSelection) (string, error) {
	if f.kind == subscription.TargetTeam && h.Catalog != nil {
		team, err := h.Catalog.FindTeam(ctx, common.TeamID{Value: f.id})
		if err != nil {
			return "", err
		}
		if team != nil {
			return team.Name, nil
		}
	}
	if f.kind == subscription.TargetPlayer && h.Rosters != nil {
		player, err := h.Rosters.FindPlayer(ctx, common.PlayerID{Value: f.id})
		if err != nil {
			return "", err
		}
		if player != nil && s.GameEnabled(player.Game) {
			return player.Nickname, nil
		}
	}
	return "", nil
}

func (h *UpdateHandler) changeFollow(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, f followSelection, add bool) error {
	var name string
	var err error
	if add {
		name, err = h.followName(ctx, s, f)
		if err != nil {
			return err
		}
		if name == "" {
			return h.targetsMine(ctx, target, s, 0)
		}
	}
	changed := false
	err = chat.WithSettingsTransaction(ctx, h.Chats, s.ChatID, func(tx context.Context) error {
		sub, err := h.currentFollow(tx, s.ChatID, f)
		if err != nil || (sub != nil) == add {
			return err
		}
		changed = true
		if add {
			_, err = h.Targets.SubscribeTarget(tx, subscription.TargetSubscription{ChatID: s.ChatID, Kind: f.kind, TargetID: f.id.String(), TargetName: name, SubscribedAt: h.Clock.Now(), Active: true})
			return err
		}
		name = sub.TargetName
		return h.Targets.UnsubscribeTarget(tx, s.ChatID, f.kind, f.id.String())
	})
	if err != nil {
		return err
	}
	if changed {
		kind := ternary(f.kind == subscription.TargetPlayer, "player", "target") + ternary(add, "_subscribe", "_unsubscribe")
		h.logAdminAction(ctx, s.ChatID, &cb.From, kind, name)
	}
	if f.browse {
		return h.followDetail(ctx, target, s, f)
	}
	return h.targetsMine(ctx, target, s, f.page)
}

func (h *UpdateHandler) setFollowMode(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, f followSelection, only bool) error {
	store, ok := h.Targets.(subscription.TargetModeRepository)
	if !ok {
		return newValidationError("follow modes unavailable")
	}
	mode := subscription.OfferAndMatches
	if only {
		mode = subscription.MatchesOnly
	}
	sub, err := store.SetTargetMode(ctx, s.ChatID, f.kind, f.id.String(), mode)
	if err != nil {
		return err
	}
	if sub != nil {
		label := h.Texts.Get(ternary(only, "follow.matches_only", "follow.offer_and_matches"), s.Locale)
		h.logAdminAction(ctx, s.ChatID, &cb.From, "follow_mode", sub.TargetName+": "+label)
	}
	return h.followDetail(ctx, target, s, f)
}

func (h *UpdateHandler) followDetail(ctx context.Context, target replyTarget, s chat.Settings, f followSelection) error {
	current, err := h.currentFollow(ctx, s.ChatID, f)
	if err != nil {
		return err
	}
	back := "fl:mine:" + strconv.Itoa(f.page)
	if f.browse {
		back = ternary(f.kind == subscription.TargetTeam, "fl:browse:", "fl:pbrowse:") + strconv.Itoa(f.page)
	}
	var rows [][]InlineButton
	var text string
	if current == nil {
		if !f.browse {
			return h.targetsMine(ctx, target, s, f.page)
		}
		name, err := h.followName(ctx, s, f)
		if err != nil {
			return err
		}
		if name == "" {
			return h.refuse(ctx, target, s.Locale, back)
		}
		text = bold(escapeHTML(name)) + "\n" + h.Texts.Get("follow.confirm_add", s.Locale)
		rows = append(rows, []InlineButton{button(h.Texts.Get("follow.add", s.Locale), f.route("+"))})
	} else {
		text = bold(escapeHTML(current.TargetName)) + "\n" + h.Texts.Get("follow.mode_explainer", s.Locale)
		year := h.Clock.Now().In(chat.ZoneOrDefault(s.Timezone)).Year()
		rows = append(rows, []InlineButton{button(h.Texts.Get("follow.stats_title", s.Locale), (followBoard{followSelection: f, managed: true}).data(year, 0))})
		if _, ok := h.Targets.(subscription.TargetModeRepository); ok {
			only := current.Mode == subscription.MatchesOnly
			rows = append(rows, h.switchRow(s.Locale, "follow.matches_only", f.route("m"), only), h.switchRow(s.Locale, "follow.offer_and_matches", f.route("o"), !only))
		}
		rows = append(rows, []InlineButton{button(h.Texts.Get("targets.unfollow", s.Locale), f.route("-"))})
	}
	rows = append(rows, []InlineButton{h.backButton(s.Locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) targetsMine(ctx context.Context, target replyTarget, s chat.Settings, page int) error {
	subs, err := h.Targets.TargetSubscriptions(ctx, s.ChatID)
	if err != nil {
		return err
	}
	active := make([]subscription.TargetSubscription, 0, len(subs))
	for _, sub := range subs {
		if sub.Active {
			active = append(active, sub)
		}
	}
	pages := max(1, (len(active)+targetBrowsePageSize-1)/targetBrowsePageSize)
	page = clampPage(page, pages)
	start := page * targetBrowsePageSize
	var rows [][]InlineButton
	for _, sub := range active[start:min(start+targetBrowsePageSize, len(active))] {
		id, err := uuid.Parse(sub.TargetID)
		if err != nil {
			return err
		}
		f := followSelection{kind: sub.Kind, id: id, page: page}
		label := ternary(sub.Kind == subscription.TargetTeam, "👥 ", "👤 ") + truncate(sub.TargetName, 34)
		rows = append(rows, []InlineButton{button(label, f.route("i"))})
	}
	text := h.Texts.Get("targets.empty", s.Locale)
	if len(rows) > 0 {
		text = bold(h.Texts.Get("targets.mine", s.Locale))
	}
	if nav := paginationRow(page, pages, fmt.Sprintf("%d / %d", page+1, pages), func(p int) string { return "fl:mine:" + strconv.Itoa(p) }); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, []InlineButton{h.backButton(s.Locale, "admin:targets")})
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}
