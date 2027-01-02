package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

// Keep personal and managed-chat settings separate so a person can't accidentally
// change a whole chat while adjusting their own preferences.
// The shared menu surface supplies moderator assignment and the change log.

// MiniAppSettings is everything these endpoints read and write.
type MiniAppSettings interface {
	Find(ctx context.Context, chatID common.ChatID) (*chat.Settings, error)
	Save(ctx context.Context, settings chat.Settings) (chat.Settings, error)
	ManagedChats(ctx context.Context, userID common.UserID) ([]chat.Settings, error)
	chat.ManagedChatIndex
	SetEnabledGames(ctx context.Context, chatID common.ChatID, games []competition.GameCode) error
	SetAutoSubscribeGame(ctx context.Context, chatID common.ChatID, game competition.GameCode, on bool) error

	UserLocale(ctx context.Context, userID common.UserID) (*common.LocaleCode, error)
	SetUserLocale(ctx context.Context, userID common.UserID, locale common.LocaleCode) error
	UserTimezone(ctx context.Context, userID common.UserID) (*string, error)
	SetUserTimezone(ctx context.Context, userID common.UserID, timezone string) error
	Nickname(ctx context.Context, userID common.UserID) (*string, error)
	SetNickname(ctx context.Context, userID common.UserID, nickname string) error
}

// MiniAppAuthorizer answers whether this person may change that chat.
type MiniAppAuthorizer interface {
	HasPermission(ctx context.Context, chatID common.ChatID, userID common.UserID, permission chat.Permission) (bool, error)
}

// switchDTO is one boolean setting as the app renders it: a label key the
// page already knows, and the state. Sent as a list rather than as named
// fields so a new switch on the server appears in the app without the page
// having to be taught about it.
type switchDTO struct {
	Category string `json:"category,omitempty"`
	Kind     string `json:"kind"`
	On       bool   `json:"on"`
}

// personalSettingsDTO is what somebody sets for themselves.
type personalSettingsDTO struct {
	Locale string `json:"locale"`
	// Timezone is empty when they have never chosen one, in which case
	// every private screen falls back to the chat's — which is a real
	// state and the screen says so rather than inventing UTC.
	Timezone string `json:"timezone"`
	// Nickname is the name leaderboards use; empty means their Telegram
	// name is used as-is.
	Nickname string      `json:"nickname"`
	Notify   []switchDTO `json:"notify"`
}

// chatSettingsDTO is what a manager sets for one chat.
type chatSettingsDTO struct {
	OddsPolicy                prediction.OddsPolicy `json:"odds_policy"`
	PreviewMatchID            string                `json:"preview_match_id,omitempty"`
	PollMediaMode             string                `json:"poll_media_mode"`
	NotifyPreset              string                `json:"notify_preset"`
	DefaultTopicID            *int64                `json:"default_topic_id"`
	ID                        int64                 `json:"id"`
	Title                     string                `json:"title"`
	Locale                    string                `json:"locale"`
	Timezone                  string                `json:"timezone"`
	StreamLanguage            string                `json:"stream_language"`
	PublishMatchesImmediately bool                  `json:"publish_matches_immediately"`
	TopTierOnly               bool                  `json:"top_tier_only"`
	PreferHLTVFlag            bool                  `json:"prefer_hltv_flags"`
	// QuietFrom/QuietTo are minutes since local midnight, -1 when the chat
	// has no quiet window at all.
	QuietFrom             int                    `json:"quiet_from"`
	QuietTo               int                    `json:"quiet_to"`
	PointsScopes          []pointsScopeDTO       `json:"points_scopes,omitempty"`
	PointsMode            competition.PointsMode `json:"points_mode"`
	NotificationMode      chat.NotificationMode  `json:"notification_mode"`
	EventTableMode        chat.EventTableMode    `json:"event_table_mode"`
	ExactTiebreak         bool                   `json:"exact_tiebreak"`
	QuietSilent           bool                   `json:"quiet_silent"`
	ResultPlainText       bool                   `json:"result_plain_text"`
	MatchUpdatesImmediate bool                   `json:"match_updates_immediate"`
	AIBenchmarkRanked     bool                   `json:"ai_benchmark_ranked"`
	ResultLeaderboardSize int                    `json:"result_leaderboard_size"`
	// Games and AutoSubscribe are the full catalogue with a flag each, not
	// only the enabled ones: a list that hides what is off can't be used
	// to turn anything on.
	Games         []gameToggleDTO `json:"games"`
	Notify        []switchDTO     `json:"notify"`
	CanStartSetup bool            `json:"can_start_setup"`
	CanManage     bool            `json:"can_manage"`
	ModeratorsURL string          `json:"moderators_hint,omitempty"`
}

type gameToggleDTO struct {
	Game          string `json:"game"`
	Enabled       bool   `json:"enabled"`
	AutoSubscribe bool   `json:"auto_subscribe"`
}

type settingsDTO struct {
	Personal personalSettingsDTO `json:"personal"`
	Chats    []chatSettingsDTO   `json:"chats"`
}

type chatSettingsSummary struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type settingsSummary struct {
	Personal personalSettingsDTO   `json:"personal"`
	Chats    []chatSettingsSummary `json:"chats"`
}

// settingsHandler serves GET /api/miniapp/v1/me/settings.
func settingsHandler(deps MiniAppDeps, store MiniAppSettings, switches common.NotifySwitchboard, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if store == nil {
			http.Error(w, "settings are not configured", http.StatusServiceUnavailable)
			return
		}
		view := r.URL.Query().Get("view")
		var groups []chat.ManagedChatSummary
		var err error
		if view != "personal" {
			groups, err = editableChats(r.Context(), store, authz, user.ID)
			if err != nil {
				miniAppError(w, deps.Log, "settings unavailable", err)
				return
			}
		}
		details := groups
		if view == "summary" {
			details = nil
		}
		body, err := readSettings(r.Context(), store, switches, user.ID, user.Locale, details)
		if err != nil {
			miniAppError(w, deps.Log, "settings unavailable", err)
			return
		}
		w.Header().Set("Content-Language", common.LocaleFrom(body.Personal.Locale).Language())
		switch view {
		case "personal":
			writeJSON(w, body.Personal)
		case "summary":
			summary := settingsSummary{Personal: body.Personal, Chats: make([]chatSettingsSummary, 0, len(groups))}
			for _, group := range groups {
				summary.Chats = append(summary.Chats, chatSettingsSummary{ID: group.ChatID.Value, Title: group.Title})
			}
			writeJSON(w, summary)
		default:
			writeJSON(w, body)
		}
	})
}

func readPersonalSettings(ctx context.Context, store MiniAppSettings, switches common.NotifySwitchboard, userID common.UserID, locale common.LocaleCode) (personalSettingsDTO, error) {
	var personal personalSettingsDTO
	personal.Locale = string(locale)
	savedLocale, err := store.UserLocale(ctx, userID)
	if err != nil {
		return personalSettingsDTO{}, err
	}
	if savedLocale != nil {
		personal.Locale = string(*savedLocale)
	}
	zone, err := store.UserTimezone(ctx, userID)
	if err != nil {
		return personalSettingsDTO{}, err
	}
	if zone != nil {
		personal.Timezone = *zone
	}
	nickname, err := store.Nickname(ctx, userID)
	if err != nil {
		return personalSettingsDTO{}, err
	}
	if nickname != nil {
		personal.Nickname = *nickname
	}
	stored, err := storedSwitches(ctx, switches, common.ScopeUser, userID.Value)
	if err != nil {
		return personalSettingsDTO{}, err
	}

	personal.Notify = switchViews(common.ScopeUser, personalNotifyKinds(), stored)
	return personal, nil
}

func editableChats(ctx context.Context, store MiniAppSettings, authz MiniAppAuthorizer, user common.UserID) ([]chat.ManagedChatSummary, error) {
	if authz == nil {
		return nil, nil
	}
	return chat.CheckedManagedChats(ctx, store, user, func(ctx context.Context, id common.ChatID) (bool, error) {
		return authz.HasPermission(ctx, id, user, chat.PermissionManageGroupSettings)
	})
}

func readSettings(ctx context.Context, store MiniAppSettings, switches common.NotifySwitchboard, userID common.UserID, locale common.LocaleCode, editable []chat.ManagedChatSummary) (settingsDTO, error) {
	personal, err := readPersonalSettings(ctx, store, switches, userID, locale)
	if err != nil {
		return settingsDTO{}, err
	}
	body := settingsDTO{Personal: personal, Chats: make([]chatSettingsDTO, 0, len(editable))}
	if len(editable) == 0 {
		return body, nil
	}
	allowed := make(map[common.ChatID]bool, len(editable))
	for _, group := range editable {
		allowed[group.ChatID] = true
	}
	chats, err := store.ManagedChats(ctx, userID)
	if err != nil {
		return settingsDTO{}, err
	}
	for _, settings := range chats {
		if !allowed[settings.ChatID] || !settings.Active {
			continue
		}
		delete(allowed, settings.ChatID)
		view, err := chatSettingsView(ctx, switches, settings)
		if err != nil {
			return settingsDTO{}, err
		}
		body.Chats = append(body.Chats, view)
	}
	return body, nil
}

func chatSettingsView(ctx context.Context, switches common.NotifySwitchboard, settings chat.Settings) (chatSettingsDTO, error) {
	view := chatSettingsDTO{
		OddsPolicy: prediction.DefaultOddsPolicy(),
		ID:         settings.ChatID.Value, Title: settings.Title,
		DefaultTopicID: settings.DefaultTopicID,
		Locale:         string(settings.Locale), Timezone: settings.Timezone,
		StreamLanguage:            string(settings.StreamLocale()),
		TopTierOnly:               settings.DefaultTopTierOnly,
		PublishMatchesImmediately: settings.PublishMatchesImmediately,
		PreferHLTVFlag:            settings.PreferHLTVFlags,
		QuietFrom:                 -1, QuietTo: -1,
		CanManage:             true,
		ResultLeaderboardSize: settings.ResultLeaderboardSize,
		PointsMode:            settings.PointsMode,
		NotificationMode:      settings.NotificationMode,
		EventTableMode:        settings.EventTableMode,
		ExactTiebreak:         settings.ExactTiebreak, QuietSilent: settings.QuietSilent,
		ResultPlainText:       settings.ResultPlainText,
		MatchUpdatesImmediate: settings.MatchUpdatesImmediate,
		AIBenchmarkRanked:     settings.AIBenchmarkRanked,
	}
	if policies, ok := switches.(prediction.OddsPolicyStore); ok {
		policy, err := policies.OddsPolicy(ctx, settings.ChatID)
		if err != nil {
			return chatSettingsDTO{}, err
		}
		view.OddsPolicy = policy
	}
	if !view.PointsMode.Valid() {
		view.PointsMode = competition.PointsCurrent
	}
	if view.ResultLeaderboardSize == 0 {
		view.ResultLeaderboardSize = 5
	}
	if settings.QuietHoursSet() {
		view.QuietFrom, view.QuietTo = *settings.QuietFromMinute, *settings.QuietToMinute
	}

	if previews, ok := switches.(interface {
		PollPreviewMatch(context.Context, common.ChatID) (*common.MatchID, error)
	}); ok {
		id, err := previews.PollPreviewMatch(ctx, settings.ChatID)
		if err != nil {
			return chatSettingsDTO{}, err
		}
		if id != nil {
			view.PreviewMatchID = id.Value.String()
		}
	}
	for _, game := range competition.Games {
		view.Games = append(view.Games, gameToggleDTO{
			Game: string(game), Enabled: settings.GameEnabled(game),
			AutoSubscribe: settings.AutoSubscribesTo(game),
		})
	}
	stored, err := storedSwitches(ctx, switches, common.ScopeChat, settings.ChatID.Value)
	if err != nil {
		return chatSettingsDTO{}, err
	}
	view.PollMediaMode, err = common.ConfiguredPollMedia(ctx, switches, settings.ChatID, stored)
	if err != nil {
		return chatSettingsDTO{}, err
	}
	view.Notify = switchViews(common.ScopeChat, chatNotifyKinds(), stored)
	prefs := map[string]bool{}
	for i, entry := range view.Notify {
		if entry.Kind == string(common.ChatPollMedia) {
			entry.On = view.PollMediaMode != "NONE"
			view.Notify[i].On = entry.On
		}
		prefs[entry.Kind] = entry.On
	}
	view.NotifyPreset = common.NotificationPresetName(prefs)
	return view, nil
}

func personalNotifyKinds() []string {
	out := make([]string, 0, len(common.PersonalNotificationKinds))
	for _, kind := range common.PersonalNotificationKinds {
		out = append(out, string(kind))
	}
	return out
}

func chatNotifyKinds() []string {
	out := make([]string, 0, len(common.ChatNotificationKinds))
	for _, kind := range common.ChatNotificationKinds {
		out = append(out, string(kind))
	}
	return out
}

func storedSwitches(ctx context.Context, switches common.NotifySwitchboard, scope common.NotifyScope, subject int64) (map[string]bool, error) {
	if switches == nil {
		return nil, nil
	}
	return switches.NotifySettings(ctx, scope, subject)
}

// Keep the catalogue order stable across refreshes.
func switchViews(scope common.NotifyScope, kinds []string, stored map[string]bool) []switchDTO {
	out := make([]switchDTO, 0, len(kinds))
	for _, kind := range kinds {
		on := stored[kind]
		if scope == common.ScopeChat {
			on = common.ChatNotificationEnabled(stored, common.ChatNotificationKind(kind))
		}
		out = append(out, switchDTO{Category: common.PreferenceCategory(scope, kind), Kind: kind, On: on})
	}
	return out
}

// personalPatch is the writable half of a person's own settings. Every
// field is a pointer: a PATCH says what changed and stays silent about
// everything else, so two screens open at once can't overwrite each
// other's untouched fields.
type personalPatch struct {
	Locale   *string `json:"locale"`
	Timezone *string `json:"timezone"`
	Nickname *string `json:"nickname"`
	Notify   *struct {
		Kind string `json:"kind"`
		On   bool   `json:"on"`
	} `json:"notify"`
}

// patchSettingsHandler serves PATCH /api/miniapp/v1/me/settings.
func patchSettingsHandler(deps MiniAppDeps, store MiniAppSettings, switches common.NotifySwitchboard, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if store == nil {
			http.Error(w, "settings are not configured", http.StatusServiceUnavailable)
			return
		}
		var patch personalPatch
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, settingsPatchMaxBytes)).Decode(&patch); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		var body settingsDTO
		personalOnly := r.URL.Query().Get("view") == "personal"
		var editable []chat.ManagedChatSummary
		var err error
		if !personalOnly {
			// Complete external role checks before opening the write transaction.
			editable, err = editableChats(r.Context(), store, authz, user.ID)
			if err != nil {
				miniAppError(w, deps.Log, "settings unavailable", err)
				return
			}
		}
		update := func(ctx context.Context) error {
			if err := applyPersonalPatch(ctx, store, switches, user.ID, patch); err != nil {
				return err
			}
			var err error
			if personalOnly {
				body.Personal, err = readPersonalSettings(ctx, store, switches, user.ID, user.Locale)
				return err
			}
			body, err = readSettings(ctx, store, switches, user.ID, user.Locale, editable)
			return err
		}
		if deps.RunTx != nil {
			err = deps.RunTx(r.Context(), update)
		} else {
			err = update(r.Context())
		}
		if err != nil {
			if errors.Is(err, errInvalidSetting) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			miniAppError(w, deps.Log, "could not save the setting", err)
			return
		}
		w.Header().Set("Content-Language", common.LocaleFrom(body.Personal.Locale).Language())
		if personalOnly {
			writeJSON(w, body.Personal)
			return
		}
		writeJSON(w, body)
	})
}

func applyPersonalPatch(ctx context.Context, store MiniAppSettings, switches common.NotifySwitchboard, userID common.UserID, patch personalPatch) error {
	if err := applyPersonalIdentity(ctx, store, userID, patch); err != nil {
		return err
	}
	if patch.Notify != nil {
		kind := common.NotificationKind(patch.Notify.Kind)
		if !common.KnownNotificationKind(kind) || switches == nil {
			return errInvalidSetting
		}
		if err := switches.SetNotifyEnabled(ctx, common.ScopeUser, userID.Value, patch.Notify.Kind, patch.Notify.On); err != nil {
			return err
		}
	}
	return nil
}

// applyPersonalIdentity is the half of the patch about who somebody is and
// where they are: language, timezone, the name leaderboards use.
func applyPersonalIdentity(ctx context.Context, store MiniAppSettings, userID common.UserID, patch personalPatch) error {
	if patch.Locale != nil {
		locale, ok := parseLocale(*patch.Locale)
		if !ok {
			return errInvalidSetting
		}
		if err := store.SetUserLocale(ctx, userID, locale); err != nil {
			return err
		}
	}
	if patch.Timezone != nil {
		// An empty string clears it, which is how somebody goes back to
		// following the chat's zone.
		zone := strings.TrimSpace(*patch.Timezone)
		if zone != "" && !validTimezone(zone) {
			return errInvalidSetting
		}
		if err := store.SetUserTimezone(ctx, userID, zone); err != nil {
			return err
		}
	}
	if patch.Nickname != nil {
		name := strings.TrimSpace(*patch.Nickname)
		if len([]rune(name)) > nicknameMaxRunes {
			return errInvalidSetting
		}
		if err := store.SetNickname(ctx, userID, name); err != nil {
			return err
		}
	}
	return nil
}

// chatPatch is the writable half of a chat's settings.
type chatPatch struct {
	OddsPreset                *string                 `json:"odds_preset"`
	OddsPolicy                *prediction.OddsPolicy  `json:"odds_policy"`
	PollMediaMode             *string                 `json:"poll_media_mode"`
	DefaultTopicID            *int64                  `json:"default_topic_id"`
	Locale                    *string                 `json:"locale"`
	Timezone                  *string                 `json:"timezone"`
	StreamLanguage            *string                 `json:"stream_language"`
	PublishMatchesImmediately *bool                   `json:"publish_matches_immediately"`
	TopTierOnly               *bool                   `json:"top_tier_only"`
	PreferHLTVFlag            *bool                   `json:"prefer_hltv_flags"`
	QuietFrom                 *int                    `json:"quiet_from"`
	QuietTo                   *int                    `json:"quiet_to"`
	PointsScope               *pointsScopeDTO         `json:"points_scope"`
	PointsMode                *competition.PointsMode `json:"points_mode"`
	NotificationMode          *chat.NotificationMode  `json:"notification_mode"`
	EventTableMode            *chat.EventTableMode    `json:"event_table_mode"`
	ExactTiebreak             *bool                   `json:"exact_tiebreak"`
	QuietSilent               *bool                   `json:"quiet_silent"`
	ResultPlainText           *bool                   `json:"result_plain_text"`
	MatchUpdatesImmediate     *bool                   `json:"match_updates_immediate"`
	AIBenchmarkRanked         *bool                   `json:"ai_benchmark_ranked"`
	ResultLeaderboardSize     *int                    `json:"result_leaderboard_size"`
	Game                      *struct {
		Game          string `json:"game"`
		Enabled       *bool  `json:"enabled"`
		AutoSubscribe *bool  `json:"auto_subscribe"`
	} `json:"game"`
	Notify *struct {
		Kind string `json:"kind"`
		On   bool   `json:"on"`
	} `json:"notify"`
}

// patchChatSettingsHandler serves PATCH /api/miniapp/v1/chats/{id}/settings.
//
// The permission is re-checked here on every write, never carried over
// from whatever the list said when the screen was opened: rights can be
// taken away while somebody has the app in front of them, and a screen is
// not an authorization.
func patchChatSettingsHandler(deps MiniAppDeps, store MiniAppSettings, switches common.NotifySwitchboard, authz MiniAppAuthorizer) http.Handler {
	return withManagedChatSettings(deps, store, authz, func(w http.ResponseWriter, r *http.Request, user authenticatedUser, id common.ChatID, admin bool) {
		var patch chatPatch
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, settingsPatchMaxBytes)).Decode(&patch); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		view, err := updateManagedChatSettings(r.Context(), store, switches, id, patch)
		if err != nil {
			switch {
			case errors.Is(err, errGameApprovalRequired):
				http.Error(w, errGameApprovalRequired.Error(), http.StatusConflict)
			case errors.Is(err, errChatSettingsNotFound):
				http.Error(w, "chat not found", http.StatusNotFound)
			case errors.Is(err, errInvalidSetting):
				http.Error(w, err.Error(), http.StatusBadRequest)
			default:
				miniAppError(w, deps.Log, "could not save the setting", err)
			}
			return
		}
		recordMiniAppChatSettingsChange(r.Context(), deps, id, user)
		view.CanStartSetup = admin
		writeJSON(w, view)
	})
}

func getChatSettingsHandler(deps MiniAppDeps, store MiniAppSettings, switches common.NotifySwitchboard, authz MiniAppAuthorizer) http.Handler {
	return withManagedChatSettings(deps, store, authz, func(w http.ResponseWriter, r *http.Request, _ authenticatedUser, id common.ChatID, admin bool) {
		settings, err := store.Find(r.Context(), id)
		if err != nil {
			miniAppError(w, deps.Log, "group settings unavailable", err)
			return
		}
		if settings == nil || !settings.Active {
			http.Error(w, "chat not found", http.StatusNotFound)
			return
		}
		view, err := managedSettingsView(r.Context(), store, switches, *settings)
		if err != nil {
			miniAppError(w, deps.Log, "group settings unavailable", err)
			return
		}
		view.CanStartSetup = admin
		writeJSON(w, view)
	})
}

func settingsPermission(ctx context.Context, authz MiniAppAuthorizer, id common.ChatID, user common.UserID) (chat.PermissionDecision, error) {
	if checker, ok := authz.(interface {
		CheckPermission(context.Context, common.ChatID, common.UserID, chat.Permission) (chat.PermissionDecision, error)
	}); ok {
		return checker.CheckPermission(ctx, id, user, chat.PermissionManageGroupSettings)
	}
	allowed, err := authz.HasPermission(ctx, id, user, chat.PermissionManageGroupSettings)
	return chat.PermissionDecision{Allowed: allowed}, err
}

func withManagedChatSettings(deps MiniAppDeps, store MiniAppSettings, authz MiniAppAuthorizer, next func(http.ResponseWriter, *http.Request, authenticatedUser, common.ChatID, bool)) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if store == nil || authz == nil {
			http.Error(w, "settings are not configured", http.StatusServiceUnavailable)
			return
		}
		chatID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || chatID >= 0 {
			http.Error(w, "invalid chat id", http.StatusBadRequest)
			return
		}
		id := common.ChatID{Value: chatID}

		decision, err := settingsPermission(r.Context(), authz, id, user.ID)
		if err != nil && !chat.IsAccessDenied(err) {
			miniAppError(w, deps.Log, "permission check failed", err)
			return
		}
		if err != nil || !decision.Allowed {
			http.Error(w, "not a manager of this chat", http.StatusForbidden)
			return
		}

		next(w, r, user, id, decision.TelegramAdmin)
	})
}

func recordMiniAppChatSettingsChange(ctx context.Context, deps MiniAppDeps, id common.ChatID, user authenticatedUser) {
	if deps.AdminActions == nil {
		return
	}
	name := strings.TrimSpace(user.Profile.FirstName + " " + user.Profile.LastName)
	if name == "" {
		name = user.ID.String()
	}
	err := deps.AdminActions.Record(ctx, chat.AdminAction{
		ChatID: id, ActorID: user.ID, ActorName: name, Kind: "miniapp_settings", CreatedAt: deps.Clock.Now(),
	})
	if err != nil && deps.Log != nil {
		deps.Log.WarnContext(ctx, "mini app settings audit unavailable", miniAppErrorType(err))
	}
}

var errChatSettingsNotFound = errors.New("chat settings not found")
var errGameApprovalRequired = errors.New("game disable requires approval")

func updateManagedChatSettings(ctx context.Context, store MiniAppSettings, switches common.NotifySwitchboard, id common.ChatID, patch chatPatch) (chatSettingsDTO, error) {
	var view chatSettingsDTO
	err := chat.WithSettingsTransaction(ctx, store, id, func(txCtx context.Context) error {
		settings, err := store.Find(txCtx, id)
		if err != nil {
			return err
		}
		if settings == nil || !settings.Active {
			return errChatSettingsNotFound
		}
		if err := applyChatPatch(txCtx, store, switches, *settings, patch); err != nil {
			return err
		}
		updated, err := store.Find(txCtx, id)
		if err != nil {
			return err
		}
		if updated == nil || !updated.Active {
			return errChatSettingsNotFound
		}
		view, err = managedSettingsView(txCtx, store, switches, *updated)
		return err
	})
	return view, err
}

//nolint:gocyclo // a patch of N independent optional fields is N independent branches; splitting it would only move the same count into helpers that each read worse
func applyChatPatch(ctx context.Context, store MiniAppSettings, switches common.NotifySwitchboard, settings chat.Settings, patch chatPatch) error {
	if patch.PointsScope != nil {
		other := patch
		other.PointsScope = nil
		if other != (chatPatch{}) {
			return errInvalidSetting
		}
		return applyPointsScope(ctx, store, settings.ChatID, *patch.PointsScope)
	}
	if patch.OddsPreset != nil {
		policy, points, err := prediction.OddsPreset(*patch.OddsPreset)
		if err != nil || patch.OddsPolicy != nil || patch.PointsMode != nil {
			return errInvalidSetting
		}
		patch.OddsPolicy = &policy
		patch.PointsMode = points
	}
	if patch.Game != nil {
		if !knownGame(competition.GameCode(strings.ToUpper(patch.Game.Game))) {
			return errInvalidSetting
		}
		if patch.Game.Enabled != nil && !*patch.Game.Enabled {
			return errGameApprovalRequired
		}
	}
	if patch.NotificationMode != nil && !patch.NotificationMode.Valid() {
		return errInvalidSetting
	}
	if patch.EventTableMode != nil && !patch.EventTableMode.Valid() {
		return errInvalidSetting
	}
	if patch.PointsMode != nil && !patch.PointsMode.Valid() {
		return errInvalidSetting
	}
	if patch.OddsPolicy != nil {
		policies, ok := store.(prediction.OddsPolicyStore)
		if !ok || patch.OddsPolicy.Validate() != nil {
			return errInvalidSetting
		}
		if err := policies.SetOddsPolicy(ctx, settings.ChatID, *patch.OddsPolicy); err != nil {
			return err
		}
	}
	// The satellite tables first: they are their own writes and don't
	// travel through Save.
	if patch.PollMediaMode != nil {
		modes, ok := store.(interface {
			SetPollMediaMode(context.Context, common.ChatID, string) error
		})
		if !ok {
			return errInvalidSetting
		}
		mode := *patch.PollMediaMode
		if mode != "NONE" && mode != "PHOTO" && mode != "ANIMATION" {
			return errInvalidSetting
		}
		if err := modes.SetPollMediaMode(ctx, settings.ChatID, mode); err != nil {
			return err
		}
	}
	if patch.Game != nil {
		game := competition.GameCode(strings.ToUpper(patch.Game.Game))
		if patch.Game.Enabled != nil && !settings.GameEnabled(game) {
			games := append(settings.EnabledGames, game)
			if err := store.SetEnabledGames(ctx, settings.ChatID, games); err != nil {
				return err
			}
		}
		if patch.Game.AutoSubscribe != nil {
			if err := store.SetAutoSubscribeGame(ctx, settings.ChatID, game, *patch.Game.AutoSubscribe); err != nil {
				return err
			}
		}
	}
	if patch.Notify != nil {
		kind := common.ChatNotificationKind(patch.Notify.Kind)
		if !common.KnownChatNotification(kind) || switches == nil {
			return errInvalidSetting
		}
		if err := switches.SetNotifyEnabled(ctx, common.ScopeChat, settings.ChatID.Value, patch.Notify.Kind, patch.Notify.On); err != nil {
			return err
		}
	}

	changed := false
	if patch.NotificationMode != nil {
		settings.NotificationMode, changed = *patch.NotificationMode, true
	}
	if patch.EventTableMode != nil {
		settings.EventTableMode, changed = *patch.EventTableMode, true
	}
	if patch.ExactTiebreak != nil {
		settings.ExactTiebreak, changed = *patch.ExactTiebreak, true
	}
	if patch.QuietSilent != nil {
		settings.QuietSilent, changed = *patch.QuietSilent, true
	}
	if patch.PointsMode != nil {
		settings.PointsMode, changed = *patch.PointsMode, true
	}
	if patch.DefaultTopicID != nil {
		if *patch.DefaultTopicID < 0 {
			return errInvalidSetting
		}
		settings.DefaultTopicID = nil
		if *patch.DefaultTopicID > 0 {
			settings.DefaultTopicID = patch.DefaultTopicID
		}
		changed = true
	}
	if patch.AIBenchmarkRanked != nil {
		settings.AIBenchmarkRanked, changed = *patch.AIBenchmarkRanked, true
	}
	if patch.MatchUpdatesImmediate != nil {
		settings.MatchUpdatesImmediate, changed = *patch.MatchUpdatesImmediate, true
	}
	if patch.ResultPlainText != nil {
		settings.ResultPlainText, changed = *patch.ResultPlainText, true
	}
	if patch.ResultLeaderboardSize != nil {
		size := *patch.ResultLeaderboardSize
		if size != 5 && size != 10 && size != 15 && size != -1 {
			return errInvalidSetting
		}
		settings.ResultLeaderboardSize, changed = size, true
	}
	if patch.Locale != nil {
		locale, ok := parseLocale(*patch.Locale)
		if !ok {
			return errInvalidSetting
		}
		settings.Locale, changed = locale, true
	}
	if patch.StreamLanguage != nil {
		locale, ok := parseLocale(*patch.StreamLanguage)
		if !ok {
			return errInvalidSetting
		}
		settings.StreamLanguage, changed = locale, true
	}
	if patch.Timezone != nil {
		if !validTimezone(*patch.Timezone) {
			return errInvalidSetting
		}
		settings.Timezone, changed = *patch.Timezone, true
	}
	if patch.PublishMatchesImmediately != nil {
		settings.PublishMatchesImmediately, changed = *patch.PublishMatchesImmediately, true
	}
	if patch.TopTierOnly != nil {
		settings.DefaultTopTierOnly, changed = *patch.TopTierOnly, true
	}
	if patch.PreferHLTVFlag != nil {
		settings.PreferHLTVFlags, changed = *patch.PreferHLTVFlag, true
	}
	if patch.QuietFrom != nil || patch.QuietTo != nil {
		if err := applyQuietHours(&settings, patch); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	_, err := store.Save(ctx, settings)
	return err
}

// applyQuietHours sets or clears the window. Either bound at -1 clears it,
// which is how a chat goes back to being reachable at any hour.
func applyQuietHours(settings *chat.Settings, patch chatPatch) error {
	from, to := -1, -1
	if settings.QuietHoursSet() {
		from, to = *settings.QuietFromMinute, *settings.QuietToMinute
	}
	if patch.QuietFrom != nil {
		from = *patch.QuietFrom
	}
	if patch.QuietTo != nil {
		to = *patch.QuietTo
	}
	if from < -1 || to < -1 || from >= minutesPerDay || to >= minutesPerDay {
		return errInvalidSetting
	}
	if (patch.QuietFrom != nil && from == -1) || (patch.QuietTo != nil && to == -1) {
		settings.QuietFromMinute, settings.QuietToMinute = nil, nil
		return nil
	}
	if from < 0 || to < 0 || from == to {
		return errInvalidSetting
	}
	settings.QuietFromMinute, settings.QuietToMinute = &from, &to
	return nil
}

func knownGame(game competition.GameCode) bool {
	for _, known := range competition.Games {
		if known == game {
			return true
		}
	}
	return false
}

const (
	// settingsPatchMaxBytes bounds a settings body. These carry one field
	// each; anything larger isn't a setting.
	settingsPatchMaxBytes = 4 << 10
	// nicknameMaxRunes mirrors the bot's own limit for the same field, so
	// a name accepted here is a name the leaderboards can render.
	nicknameMaxRunes = 40
	minutesPerDay    = 24 * 60
)

// errInvalidSetting is a refusal the caller turns into a 400. A setting
// the server doesn't recognise is never quietly ignored: a screen that
// shows a value the server did not store is worse than an error.
var errInvalidSetting = errors.New("invalid setting")

// parseLocale refuses a language the bot doesn't speak.
//
// Checked on the raw string rather than through common.LocaleFrom, which
// answers Russian for anything it doesn't recognise — a sensible default
// when reading Telegram's own language hint, and silent data loss when
// reading a value somebody sent us on purpose.
func parseLocale(value string) (common.LocaleCode, bool) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case string(common.LocaleRU):
		return common.LocaleRU, true
	case string(common.LocaleEN):
		return common.LocaleEN, true
	default:
		return "", false
	}
}

// validTimezone accepts only a zone the runtime can load, which
// is the same check the bot's /timezone command makes.
func validTimezone(name string) bool {
	_, err := time.LoadLocation(name)
	return err == nil
}
