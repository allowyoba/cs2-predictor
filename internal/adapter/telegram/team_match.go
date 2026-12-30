package telegram

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

// The team-identity review surface: /team_matches (a global, chat-
// independent DM screen — every other admin surface in this file is scoped
// to one group's settings, this one isn't, since Valve VRS identity is a
// bot-wide concern) and /team_match_admin (root-operator-only appointment
// of the delegated operator tier). See internal/app/team_match.go for the
// pipeline these screens are the human-facing end of.

const teamMatchQueuePageSize = 8

// isRootTeamMatchOperator reports whether userID is one of the fixed root
// operators (Config.TeamMatchOperatorChatIDs, from DEPLOY_NOTIFY_CHAT_IDS)
// — the only people who may appoint or revoke the delegated tier below.
func (h *UpdateHandler) isRootTeamMatchOperator(userID common.UserID) bool {
	for _, id := range h.TeamMatchOperatorChatIDs {
		if id == userID.Value {
			return true
		}
	}
	return false
}

// isTeamMatchOperator reports whether userID may use /team_matches: a root
// operator, or someone a root operator appointed via /team_match_admin.
func (h *UpdateHandler) isTeamMatchOperator(ctx context.Context, userID common.UserID) bool {
	if h.isRootTeamMatchOperator(userID) {
		return true
	}
	if h.TeamMatchOperators == nil {
		return false
	}
	ok, err := h.TeamMatchOperators.IsOperator(ctx, userID)
	return err == nil && ok
}

// handleTeamMatchAdminCommand implements "/team_match_admin [add|remove|list] [user_id]",
// root-operator-only. Deliberately plain numeric-id text rather than a
// reply-to-forward flow (like /moderator's group-chat appointment): this is
// a DM-only, chat-independent surface, and a numeric id is both simpler to
// implement and unaffected by a target's forwarding-privacy settings.
func (h *UpdateHandler) handleTeamMatchAdminCommand(ctx context.Context, chatID common.ChatID, actor common.UserID, locale common.LocaleCode, args string) error {
	if !h.isRootTeamMatchOperator(actor) {
		return chat.ErrAccessDenied
	}
	if h.TeamMatchOperators == nil {
		return newValidationError("team match operators are not configured")
	}
	replyTo := sendTarget(chatID, nil)
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return h.listTeamMatchOperators(ctx, replyTo, actor, locale)
	}
	switch fields[0] {
	case "add", "remove":
		if len(fields) != 2 {
			return newValidationError("usage: /team_match_admin %s <user_id>", fields[0])
		}
		id, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return newValidationError("invalid user id %q", fields[1])
		}
		targetID := common.UserID{Value: id}
		if fields[0] == "add" {
			if err := h.TeamMatchOperators.AddOperator(ctx, targetID, actor); err != nil {
				return err
			}
		} else if err := h.TeamMatchOperators.RemoveOperator(ctx, targetID); err != nil {
			return err
		}
		return h.listTeamMatchOperators(ctx, replyTo, actor, locale)
	case "list":
		return h.listTeamMatchOperators(ctx, replyTo, actor, locale)
	default:
		return newValidationError("usage: /team_match_admin add|remove|list [user_id]")
	}
}

// listTeamMatchOperators renders the delegated-operator roster with a
// one-tap remove button per entry, plus an "add" entry point into the
// chat/participant picker below — root-operator-only, same as every other
// call site that mutates this roster (checked here too, not just at the
// menu button that links to it, since callback data isn't otherwise
// authenticated).
func (h *UpdateHandler) listTeamMatchOperators(ctx context.Context, target replyTarget, actor common.UserID, locale common.LocaleCode) error {
	if !h.isRootTeamMatchOperator(actor) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	operators, err := h.TeamMatchOperators.ListOperators(ctx)
	if err != nil {
		return err
	}
	profiles, err := h.Chats.UserProfiles(ctx, operators)
	if err != nil {
		return err
	}
	text := bold(h.Texts.Get("teammatch.admin_title", locale))
	if len(operators) == 0 {
		text += "\n\n" + h.Texts.Get("teammatch.admin_empty", locale)
	}
	var rows [][]InlineButton
	for _, id := range operators {
		rows = append(rows, []InlineButton{button(operatorLabel(id, profiles), cbTeamMatchAdminRemove(id))})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("teammatch.admin_add", locale), "ops:reviewers:add")})
	rows = append(rows, []InlineButton{h.backButton(locale, "ops:home")})
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

// operatorLabel renders a user's display name when the bot has one cached
// (a prior /start, vote, or moderator appointment), falling back to the
// bare numeric id — the same fallback UserProfile's own callers already
// accept, since not every appointed id is guaranteed a cached profile.
func operatorLabel(id common.UserID, profiles map[common.UserID]chat.UserProfile) string {
	if p, ok := profiles[id]; ok && p.DisplayName != "" {
		return "✖ " + p.DisplayName
	}
	return fmt.Sprintf("✖ %d", id.Value)
}

func (h *UpdateHandler) teamMatchAdminAddMenu(ctx context.Context, target replyTarget, actor common.UserID, locale common.LocaleCode) error {
	if !h.isRootTeamMatchOperator(actor) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	chats, err := h.managedGroups(ctx, actor)
	if err != nil {
		return err
	}
	back := []InlineButton{h.backButton(locale, "ops:team_match_operators")}
	if len(chats) == 0 {
		return h.respond(ctx, target, h.Texts.Get("teammatch.admin_pick_chat_empty", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	if len(chats) == 1 {
		return h.teamMatchAdminPickUserMenu(ctx, target, actor, locale, chats[0].ChatID)
	}
	rows := make([][]InlineButton, 0, len(chats)+1)
	for _, c := range chats {
		rows = append(rows, []InlineButton{button(truncate(c.Title, 40), cbTeamMatchAdminPickChat(c.ChatID))})
	}
	rows = append(rows, back)
	return h.respond(ctx, target, h.Texts.Get("teammatch.admin_pick_chat_title", locale), &InlineKeyboard{InlineKeyboard: rows})
}

// teamMatchParticipantWindow mirrors TeamMatchService's own window (see
// internal/app/team_match.go) for what counts as "recent" — the pool a
// crowd-verification ask draws from is exactly the pool an operator
// appointment should draw from too: real, currently-active voters.
const teamMatchParticipantWindow = 90 * 24 * time.Hour

// teamMatchAdminPickUserMenu lists chatID's recent voters as appointment
// candidates. Batched name lookup (UserProfiles) rather than one query per
// candidate — the same N+1 this package avoids elsewhere.
func (h *UpdateHandler) teamMatchAdminPickUserMenu(ctx context.Context, target replyTarget, actor common.UserID, locale common.LocaleCode, chatID common.ChatID) error {
	if !h.isRootTeamMatchOperator(actor) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	groups, err := h.managedGroups(ctx, actor)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(groups, func(group chat.ManagedChatSummary) bool { return group.ChatID == chatID })
	if index < 0 {
		return h.refuse(ctx, target, locale, "ops:reviewers:add")
	}
	header := bold(escapeHTML(groups[index].Title)) + "\n\n"
	var participants []common.UserID
	if h.Predictions != nil {
		participants, err = h.Predictions.ChatParticipants(ctx, chatID, h.Clock.Now().Add(-teamMatchParticipantWindow))
	}
	if err != nil {
		return err
	}
	back := []InlineButton{h.backButton(locale, ternary(len(groups) == 1, "ops:team_match_operators", "ops:reviewers:add"))}
	if len(participants) == 0 {
		return h.respond(ctx, target, header+h.Texts.Get("teammatch.admin_pick_user_empty", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	profiles, err := h.Chats.UserProfiles(ctx, participants)
	if err != nil {
		return err
	}
	rows := make([][]InlineButton, 0, len(participants)+1)
	for _, id := range participants {
		if h.isRootTeamMatchOperator(id) {
			continue
		}
		label := fmt.Sprintf("%d", id.Value)
		if p, ok := profiles[id]; ok && p.DisplayName != "" {
			label = p.DisplayName
		}
		rows = append(rows, []InlineButton{button(truncate(label, 40), cbTeamMatchAdminAppoint(chatID, id))})
	}
	rows = append(rows, back)
	return h.respond(ctx, target, header+h.Texts.Get("teammatch.admin_pick_user_title", locale), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) reviewerChange(ctx context.Context, target replyTarget, actor common.UserID, locale common.LocaleCode, data string) error {
	if !h.isRootTeamMatchOperator(actor) || h.TeamMatchOperators == nil {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	raw, apply := strings.CutSuffix(data, ":ok")
	parts := strings.Split(raw, ":")
	id, err := strconv.ParseInt(parts[len(parts)-1], 36, 64)
	user := common.UserID{Value: id}
	if err != nil || id <= 0 || h.isRootTeamMatchOperator(user) {
		return h.refuse(ctx, target, locale, "ops:team_match_operators")
	}
	back := "ops:team_match_operators"
	add := parts[2] == "appoint"
	if add {
		chatID, err := h.reviewerGroup(ctx, actor, user, parts)
		if err != nil {
			return err
		}
		back = cbTeamMatchAdminPickChat(chatID)
	} else if len(parts) != 4 {
		return newValidationError("invalid reviewer action")
	}
	key := ternary(add, "teammatch.grant", "teammatch.revoke")
	if !apply {
		profiles, err := h.Chats.UserProfiles(ctx, []common.UserID{user})
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(operatorLabel(user, profiles), "✖ ")
		rows := [][]InlineButton{{button(h.Texts.Get("teammatch.apply", locale), raw+":ok")}, {h.backButton(locale, back)}}
		return h.respond(ctx, target, h.Texts.Get(key, locale, escapeHTML(name)), &InlineKeyboard{InlineKeyboard: rows})
	}
	if add {
		err = h.TeamMatchOperators.AddOperator(ctx, user, actor)
	} else {
		err = h.TeamMatchOperators.RemoveOperator(ctx, user)
	}
	if err != nil {
		return err
	}
	return h.listTeamMatchOperators(ctx, target, actor, locale)
}

func (h *UpdateHandler) reviewerGroup(ctx context.Context, actor, user common.UserID, parts []string) (common.ChatID, error) {
	if len(parts) != 5 {
		return common.ChatID{}, newValidationError("invalid reviewer action")
	}
	group, err := strconv.ParseInt(parts[3], 36, 64)
	if err != nil || group >= 0 {
		return common.ChatID{}, newValidationError("invalid reviewer group")
	}
	id := common.ChatID{Value: group}
	return id, h.validateReviewer(ctx, actor, id, user)
}

func (h *UpdateHandler) validateReviewer(ctx context.Context, actor common.UserID, id common.ChatID, user common.UserID) error {
	groups, err := h.managedGroups(ctx, actor)
	if err != nil {
		return err
	}
	if h.Predictions == nil || !slices.ContainsFunc(groups, func(g chat.ManagedChatSummary) bool { return g.ChatID == id }) {
		return chat.ErrAccessDenied
	}
	users, err := h.Predictions.ChatParticipants(ctx, id, h.Clock.Now().Add(-teamMatchParticipantWindow))
	if err != nil {
		return err
	}
	if !slices.Contains(users, user) {
		return chat.ErrAccessDenied
	}
	return nil
}

// teamMatchQueueMenu lists pending review requests, best-score first (the
// ones most likely to be a quick, confident tap come first) — bounded to a
// generous batch and paginated in Go, the same convention
// privateChatsMenu/privateBetsMenu already use for a bounded-but-sizable
// list.
func (h *UpdateHandler) teamMatchQueueMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, page int) error {
	if !h.isTeamMatchOperator(ctx, userID) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	if h.TeamMatches == nil {
		return newValidationError("team match review is not configured")
	}
	pending, err := h.TeamMatches.ListPending(ctx, 200)
	if err != nil {
		return err
	}
	// This list is opened from the system panel, so back returns there —
	// not to the personal dashboard, which is a different section
	// entirely and was never on the way here.
	back := []InlineButton{h.backButton(locale, "ops:home")}
	if len(pending) == 0 {
		return h.respond(ctx, target, bold(h.Texts.Get("teammatch.title", locale))+"\n\n"+h.Texts.Get("teammatch.empty", locale),
			&InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}

	maxPage := (len(pending) - 1) / teamMatchQueuePageSize
	if page > maxPage {
		page = maxPage
	}
	if page < 0 {
		page = 0
	}
	start := page * teamMatchQueuePageSize
	end := min(start+teamMatchQueuePageSize, len(pending))

	var rows [][]InlineButton
	for _, req := range pending[start:end] {
		label := fmt.Sprintf("%s — %d%%", truncate(req.ExternalName, 26), req.BestScore)
		rows = append(rows, []InlineButton{button(label, reviewData("open", req.ID, common.TeamID{}, page))})
	}
	totalPages := maxPage + 1
	if nav := paginationRow(page, totalPages, fmt.Sprintf("%d / %d", page+1, totalPages), func(p int) string {
		return fmt.Sprintf("review:list:%d", p)
	}); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, back)
	return h.respond(ctx, target, bold(h.Texts.Get("teammatch.title", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

// Two UUIDs fit in a Telegram callback when encoded together.
func reviewData(action string, req common.RequestID, team common.TeamID, page int) string {
	var raw [32]byte
	copy(raw[:16], req.Value[:])
	copy(raw[16:], team.Value[:])
	return fmt.Sprintf("review:%s:%d:%s", action, page, base64.RawURLEncoding.EncodeToString(raw[:]))
}

func (h *UpdateHandler) teamReviewAction(ctx context.Context, cb *CallbackQuery, target replyTarget, user common.UserID, locale common.LocaleCode, data string) (bool, error) {
	if !h.isTeamMatchOperator(ctx, user) {
		return false, h.refuse(ctx, target, locale, "ops:home")
	}
	parts := strings.Split(data, ":")
	if len(parts) != 4 || h.TeamMatches == nil {
		return true, h.expiredButton(ctx, cb.ID, locale)
	}
	page, err := strconv.Atoi(parts[2])
	raw, decodeErr := base64.RawURLEncoding.Strict().DecodeString(parts[3])
	if err != nil || page < 0 || page > 999 || decodeErr != nil || len(raw) != 32 {
		return true, h.expiredButton(ctx, cb.ID, locale)
	}
	var id common.RequestID
	var team common.TeamID
	copy(id.Value[:], raw[:16])
	copy(team.Value[:], raw[16:])
	err = h.teamReviewScreen(ctx, target, user, locale, parts[1], id, team, page)
	if errors.Is(err, enrichment.ErrTeamMatchClosed) {
		common.InvalidateNavigation(ctx)
		return true, h.alert(ctx, cb.ID, h.Texts.Get("teammatch.ask_expired", locale))
	}
	return false, err
}

func (h *UpdateHandler) teamReviewScreen(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, action string, id common.RequestID, team common.TeamID, page int) error {
	req, candidates, err := h.TeamMatches.FindRequest(ctx, id)
	if err != nil {
		return err
	}
	if req == nil || req.Status != enrichment.TeamMatchPending {
		return enrichment.ErrTeamMatchClosed
	}
	text := bold(h.Texts.Get("teammatch.title", locale)) + "\n\n" + h.Texts.Get("teammatch.card_external", locale, escapeHTML(req.ExternalName))
	candidates = candidates[:min(len(candidates), enrichment.MaxCandidatesPerRequest)]
	if action == "open" {
		var rows [][]InlineButton
		for _, c := range candidates {
			label := fmt.Sprintf("%s · %d%% (%d👍/%d👎)", truncate(c.TeamName, 22), c.Score, c.Yes, c.No)
			rows = append(rows, []InlineButton{button(label, reviewData("show", id, c.TeamID, page))})
		}
		rows = append(rows, []InlineButton{button(h.Texts.Get("teammatch.reject", locale), reviewData("show", id, common.TeamID{}, page))}, []InlineButton{h.backButton(locale, fmt.Sprintf("review:list:%d", page))})
		return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
	}
	status := enrichment.TeamMatchRejected
	var chosen *common.TeamID
	warning := h.Texts.Get("teammatch.review_reject", locale)
	if team != (common.TeamID{}) {
		i := slices.IndexFunc(candidates, func(c enrichment.TeamMatchCandidate) bool { return c.TeamID == team })
		if i < 0 {
			return enrichment.ErrTeamMatchClosed
		}
		status, chosen = enrichment.TeamMatchConfirmed, &team
		warning = h.Texts.Get("teammatch.review_pick", locale, escapeHTML(candidates[i].TeamName))
	}
	switch action {
	case "show":
		rows := [][]InlineButton{{button(h.Texts.Get("teammatch.apply", locale), reviewData("apply", id, team, page))}, {h.backButton(locale, reviewData("open", id, common.TeamID{}, page))}}
		return h.respond(ctx, target, text+"\n\n"+warning, &InlineKeyboard{InlineKeyboard: rows})
	case "apply":
		if err := h.TeamMatches.Resolve(ctx, id, status, chosen, h.Clock.Now()); err != nil {
			return err
		}
		if chosen != nil {
			h.applyCachedRanking(ctx, team, req.Source, enrichment.NormalizeTeamName(req.ExternalName))
		}
		return h.teamMatchQueueMenu(ctx, target, user, locale, page)
	default:
		return enrichment.ErrTeamMatchClosed
	}
}

// applyCachedRanking looks the just-confirmed team up in the cached
// snapshot for source and saves its ranking immediately if found — best
// effort, since the scheduled sync will pick it up on its own next run
// regardless.
func (h *UpdateHandler) applyCachedRanking(ctx context.Context, teamID common.TeamID, source enrichment.Source, externalID string) {
	if h.TeamSnapshots == nil || h.TeamRankings == nil {
		return
	}
	snapshot, err := h.TeamSnapshots.AllSnapshot(ctx, source)
	if err != nil {
		loggerFrom(ctx, h.Log).Warn("team match snapshot lookup failed after confirm", "error", err)
		return
	}
	for _, rt := range snapshot {
		if enrichment.NormalizeTeamName(rt.Identity.Name) != externalID {
			continue
		}
		ranking := enrichment.TeamRanking{
			TeamID: teamID, GlobalRank: rt.GlobalRank, RegionalRank: rt.RegionalRank,
			Region: rt.Region, Points: rt.Points, Roster: rt.Identity.Roster,
			PublishedAt: rt.PublishedAt, Source: source,
		}
		if err := h.TeamRankings.SaveRanking(ctx, ranking); err != nil {
			loggerFrom(ctx, h.Log).Warn("team match ranking save failed after confirm", "error", err)
		}
		return
	}
}

// answerTeamMatchAsk handles a crowd helper's yes/no tap (tmatch:ans:...).
// The candidate being answered about is always the request's current top
// one — not re-encoded in the callback data, which keeps it comfortably
// under Telegram's 64-byte budget; the tiny window between a question being
// sent and answered essentially never sees the top candidate change.
func (h *UpdateHandler) answerTeamMatchAsk(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, raw string) error {
	parts := strings.Split(raw, ":")
	if len(parts) != 2 {
		return newValidationError("invalid team match answer")
	}
	reqID, err := common.ParseRequestID(parts[0])
	if err != nil {
		return newValidationError("invalid team match request id")
	}
	answer := enrichment.TeamMatchAnswerNo
	if parts[1] == "yes" {
		answer = enrichment.TeamMatchAnswerYes
	}

	req, candidates, err := h.TeamMatches.FindRequest(ctx, reqID)
	if err != nil {
		return err
	}
	if req == nil || len(candidates) == 0 || req.Status != enrichment.TeamMatchPending {
		common.InvalidateNavigation(ctx)
		return h.respond(ctx, target, h.Texts.Get("teammatch.ask_expired", locale), nil)
	}
	if err := h.TeamMatches.RecordResponse(ctx, reqID, userID, candidates[0].TeamID, answer); err != nil {
		return err
	}

	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{
		button(h.Texts.Get("teammatch.continue_yes", locale), "tmatch:continue:yes"),
		button(h.Texts.Get("teammatch.continue_no", locale), "tmatch:continue:no"),
	}}}
	return h.respond(ctx, target, h.Texts.Get("teammatch.ask_thanks", locale), &kb)
}

// setTeamMatchHelperOptOut handles the "keep asking me these?" follow-up —
// see internal/domain/enrichment/team_match.go's MaxLifetimeAsksPerUser doc
// comment for why this exists alongside the lifetime cap rather than
// instead of it.
func (h *UpdateHandler) setTeamMatchHelperOptOut(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, optOut bool) error {
	if h.TeamMatchHelpers != nil {
		if err := h.TeamMatchHelpers.SetOptedOut(ctx, userID, optOut); err != nil {
			return err
		}
	}
	key := "teammatch.optin_confirmed"
	if optOut {
		key = "teammatch.optout_confirmed"
	}
	return h.respond(ctx, target, h.Texts.Get(key, locale), nil)
}
