package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// --- fakes ---

type fakeDedup struct{ claimed map[int64]bool }

func newFakeDedup() *fakeDedup { return &fakeDedup{claimed: map[int64]bool{}} }
func (d *fakeDedup) Begin(_ context.Context, id int64, receivedAt *time.Time) (common.UpdateLease, error) {
	if d.claimed[id] {
		return common.UpdateLease{Completed: true}, nil
	}
	d.claimed[id] = true
	return common.UpdateLease{Token: uuid.New(), FirstReceivedAt: receivedAt}, nil
}
func (d *fakeDedup) Finish(_ context.Context, id int64, _ uuid.UUID, success bool) error {
	if !success {
		delete(d.claimed, id)
	}
	return nil
}

type fakeChats struct {
	managedChatChecks int
	settings          map[int64]chat.Settings
	moderators        map[[2]int64]bool
	permissions       map[[2]int64][]chat.Permission
	moderatorMeta     map[[2]int64]chat.ModeratorInfo
	managed           map[[2]int64]bool
	dmSessions        map[int64]int64
	locales           map[int64]common.LocaleCode
	reachable         map[int64]bool
	notifyPrefs       map[[2]any]bool
	nicknames         map[int64]string
	profiles          map[int64]chat.UserProfile
	zones             map[int64]string
}

func newFakeChats() *fakeChats {
	return &fakeChats{
		settings: map[int64]chat.Settings{}, moderators: map[[2]int64]bool{},
		permissions:   map[[2]int64][]chat.Permission{},
		moderatorMeta: map[[2]int64]chat.ModeratorInfo{},
		managed:       map[[2]int64]bool{}, dmSessions: map[int64]int64{},
		locales: map[int64]common.LocaleCode{}, reachable: map[int64]bool{},
		notifyPrefs: map[[2]any]bool{},
		nicknames:   map[int64]string{},
		profiles:    map[int64]chat.UserProfile{},
	}
}

var _ chat.Repository = (*fakeChats)(nil)

func (f *fakeChats) RecordManaged(_ context.Context, chatID common.ChatID, userID common.UserID) error {
	f.managed[[2]int64{chatID.Value, userID.Value}] = true
	return nil
}
func (f *fakeChats) HasManagedChat(ctx context.Context, userID common.UserID) (bool, error) {
	f.managedChatChecks++
	settings, err := f.ManagedChats(ctx, userID)
	return len(settings) > 0, err
}

func (f *fakeChats) ManagedChatSummaries(ctx context.Context, userID common.UserID) ([]chat.ManagedChatSummary, error) {
	f.managedChatChecks++
	settings, err := f.ManagedChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	summaries := make([]chat.ManagedChatSummary, 0, len(settings))
	for _, group := range settings {
		if !group.Active {
			continue
		}
		summaries = append(summaries, chat.ManagedChatSummary{ChatID: group.ChatID, Title: group.Title})
	}
	return summaries, nil
}

func (f *fakeChats) ManagedChats(_ context.Context, userID common.UserID) ([]chat.Settings, error) {
	var out []chat.Settings
	for key := range f.managed {
		if key[1] != userID.Value {
			continue
		}
		if s, ok := f.settings[key[0]]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}

var _ common.NotifySwitchboard = (*fakeChats)(nil)

func (f *fakeChats) notifyKey(scope common.NotifyScope, subject int64, kind string) [2]any {
	return [2]any{string(scope) + ":" + kind, subject}
}
func (f *fakeChats) NotifyEnabled(_ context.Context, scope common.NotifyScope, subject int64, kind string) (bool, error) {
	return f.notifyPrefs[f.notifyKey(scope, subject, kind)], nil
}
func (f *fakeChats) NotifySettings(_ context.Context, scope common.NotifyScope, subject int64) (map[string]bool, error) {
	out := map[string]bool{}
	for key, on := range f.notifyPrefs {
		prefix, ok := key[0].(string)
		if !ok || key[1] != subject || !strings.HasPrefix(prefix, string(scope)+":") {
			continue
		}
		out[strings.TrimPrefix(prefix, string(scope)+":")] = on
	}
	return out, nil
}
func (f *fakeChats) SetNotifyEnabled(_ context.Context, scope common.NotifyScope, subject int64, kind string, on bool) error {
	f.notifyPrefs[f.notifyKey(scope, subject, kind)] = on
	return nil
}
func (f *fakeChats) NotifySubjects(_ context.Context, scope common.NotifyScope, kind string, candidates []int64) ([]int64, error) {
	var out []int64
	for _, id := range candidates {
		if f.notifyPrefs[f.notifyKey(scope, id, kind)] {
			out = append(out, id)
		}
	}
	return out, nil
}

// Nickname/SetNickname mirror the postgres implementation's semantics: an
// empty string clears the entry back to "unset" rather than storing "".
func (f *fakeChats) Nickname(_ context.Context, userID common.UserID) (*string, error) {
	name, ok := f.nicknames[userID.Value]
	if !ok {
		return nil, nil
	}
	return &name, nil
}
func (f *fakeChats) SetNickname(_ context.Context, userID common.UserID, nickname string) error {
	if nickname == "" {
		delete(f.nicknames, userID.Value)
		return nil
	}
	f.nicknames[userID.Value] = nickname
	return nil
}

func (f *fakeChats) SetDMSession(_ context.Context, userID common.UserID, chatID common.ChatID) error {
	f.dmSessions[userID.Value] = chatID.Value
	return nil
}
func (f *fakeChats) DMSession(_ context.Context, userID common.UserID) (*common.ChatID, error) {
	id, ok := f.dmSessions[userID.Value]
	if !ok {
		return nil, nil
	}
	return &common.ChatID{Value: id}, nil
}
func (f *fakeChats) ClearDMSession(_ context.Context, userID common.UserID) error {
	delete(f.dmSessions, userID.Value)
	return nil
}
func (f *fakeChats) ListModerators(_ context.Context, chatID common.ChatID) ([]chat.ModeratorInfo, error) {
	var out []chat.ModeratorInfo
	for key := range f.moderators {
		if key[0] == chatID.Value {
			info := chat.ModeratorInfo{UserID: common.UserID{Value: key[1]}, DisplayName: "Moderator", Permissions: f.permissions[key]}
			if meta, ok := f.moderatorMeta[key]; ok {
				info.Username, info.DisplayName, info.AppointedBy = meta.Username, meta.DisplayName, meta.AppointedBy
			}
			out = append(out, info)
		}
	}
	return out, nil
}
func (f *fakeChats) UserLocale(_ context.Context, userID common.UserID) (*common.LocaleCode, error) {
	if l, ok := f.locales[userID.Value]; ok {
		return &l, nil
	}
	return nil, nil
}
func (f *fakeChats) SetUserLocale(_ context.Context, userID common.UserID, locale common.LocaleCode) error {
	f.locales[userID.Value] = locale
	return nil
}
func (f *fakeChats) Find(_ context.Context, id common.ChatID) (*chat.Settings, error) {
	if s, ok := f.settings[id.Value]; ok {
		return &s, nil
	}
	return nil, nil
}
func (f *fakeChats) Save(_ context.Context, s chat.Settings) (chat.Settings, error) {
	f.settings[s.ChatID.Value] = s
	return s, nil
}
func (f *fakeChats) SetEnabledGames(_ context.Context, chatID common.ChatID, games []competition.GameCode) error {
	s := f.settings[chatID.Value]
	s.ChatID = chatID
	s.EnabledGames = games
	f.settings[chatID.Value] = s
	return nil
}
func (f *fakeChats) SetAutoSubscribeGame(_ context.Context, chatID common.ChatID, game competition.GameCode, enabled bool) error {
	s := f.settings[chatID.Value]
	s.ChatID = chatID
	next := make([]competition.GameCode, 0, len(s.AutoSubscribeGames)+1)
	for _, g := range s.AutoSubscribeGames {
		if g != game {
			next = append(next, g)
		}
	}
	if enabled {
		next = append(next, game)
	}
	s.AutoSubscribeGames = next
	f.settings[chatID.Value] = s
	return nil
}

// zones backs the per-user timezone; absent means "never chose one".
func (f *fakeChats) UserTimezone(_ context.Context, userID common.UserID) (*string, error) {
	if zone, ok := f.zones[userID.Value]; ok {
		return &zone, nil
	}
	return nil, nil
}
func (f *fakeChats) SetUserTimezone(_ context.Context, userID common.UserID, timezone string) error {
	if f.zones == nil {
		f.zones = map[int64]string{}
	}
	if timezone == "" {
		delete(f.zones, userID.Value)
		return nil
	}
	f.zones[userID.Value] = timezone
	return nil
}
func (f *fakeChats) IsModerator(_ context.Context, chatID common.ChatID, userID common.UserID) (bool, error) {
	return f.moderators[[2]int64{chatID.Value, userID.Value}], nil
}
func (f *fakeChats) AddModerator(_ context.Context, m chat.Moderator) error {
	key := [2]int64{m.ChatID.Value, m.UserID.Value}
	f.moderators[key] = true
	f.permissions[key] = m.Permissions
	f.moderatorMeta[key] = chat.ModeratorInfo{UserID: m.UserID, Username: m.Username, DisplayName: m.DisplayName, AppointedBy: m.AppointedBy}
	return nil
}
func (f *fakeChats) RemoveModerator(_ context.Context, chatID common.ChatID, userID common.UserID) error {
	key := [2]int64{chatID.Value, userID.Value}
	delete(f.moderators, key)
	delete(f.permissions, key)
	delete(f.moderatorMeta, key)
	return nil
}
func (f *fakeChats) ModeratorPermissions(_ context.Context, chatID common.ChatID, userID common.UserID) ([]chat.Permission, error) {
	return f.permissions[[2]int64{chatID.Value, userID.Value}], nil
}
func (f *fakeChats) SetModeratorPermissions(_ context.Context, chatID common.ChatID, userID common.UserID, permissions []chat.Permission) error {
	f.permissions[[2]int64{chatID.Value, userID.Value}] = permissions
	return nil
}
func (f *fakeChats) UserProfile(_ context.Context, userID common.UserID) (*chat.UserProfile, error) {
	if p, ok := f.profiles[userID.Value]; ok {
		return &p, nil
	}
	return nil, nil
}
func (f *fakeChats) UserProfiles(_ context.Context, userIDs []common.UserID) (map[common.UserID]chat.UserProfile, error) {
	out := make(map[common.UserID]chat.UserProfile, len(userIDs))
	for _, id := range userIDs {
		if p, ok := f.profiles[id.Value]; ok {
			out[id] = p
		}
	}
	return out, nil
}
func (f *fakeChats) EventTopic(context.Context, common.ChatID, common.EventID) (*int64, error) {
	return nil, nil
}
func (f *fakeChats) MigrateChatID(_ context.Context, oldID, newID common.ChatID) error {
	if s, ok := f.settings[oldID.Value]; ok {
		delete(f.settings, oldID.Value)
		s.ChatID = newID
		f.settings[newID.Value] = s
	}
	for key := range f.managed {
		if key[0] == oldID.Value {
			delete(f.managed, key)
			f.managed[[2]int64{newID.Value, key[1]}] = true
		}
	}
	return nil
}
func (f *fakeChats) SaveEventTopic(context.Context, chat.EventTopic) error                { return nil }
func (f *fakeChats) ClearEventTopic(context.Context, common.ChatID, common.EventID) error { return nil }

type fakeMembership struct {
	role chat.MemberRole
	err  error
}

func (m fakeMembership) Role(context.Context, common.ChatID, common.UserID) (chat.MemberRole, error) {
	if m.err != nil {
		return "", m.err
	}
	return m.role, nil
}

type fakeCatalog struct{}

func (fakeCatalog) FindTeam(context.Context, common.TeamID) (*competition.Team, error) {
	return nil, nil
}

func (fakeCatalog) SearchTeams(context.Context, string, int, []competition.GameCode) ([]competition.Team, error) {
	return nil, nil
}

func (fakeCatalog) SearchEvents(context.Context, string, int, bool, []competition.GameCode) ([]competition.Event, error) {
	return nil, nil
}
func (fakeCatalog) FindEvent(context.Context, common.EventID) (*competition.Event, error) {
	return nil, nil
}
func (fakeCatalog) FindEvents(context.Context, []common.EventID) ([]competition.Event, error) {
	return nil, nil
}
func (fakeCatalog) FindMatch(context.Context, common.MatchID) (*competition.Match, error) {
	return nil, nil
}
func (fakeCatalog) FindUnstartedMatches(context.Context, common.EventID) ([]competition.Match, error) {
	return nil, nil
}

func (fakeCatalog) HasChatSubscriptions(context.Context, common.ChatID) (bool, error) {
	return false, nil
}

func (fakeCatalog) FindChatMatches(context.Context, common.ChatID, competition.GameCode, time.Time, int) ([]competition.Match, error) {
	return nil, nil
}

// FindPlayableMatchesForEvents widens the same fixture by one status; these
// tests only ever seed unstarted matches, so it answers the same way.
func (c fakeCatalog) FindPlayableMatchesForEvents(ctx context.Context, ids []common.EventID) ([]competition.Match, error) {
	return c.FindUnstartedMatchesForEvents(ctx, ids)
}

func (fakeCatalog) FindUnstartedMatchesForEvents(context.Context, []common.EventID) ([]competition.Match, error) {
	return nil, nil
}
func (fakeCatalog) FindMatches(context.Context, common.EventID) ([]competition.Match, error) {
	return nil, nil
}
func (fakeCatalog) SaveEvent(_ context.Context, e competition.Event) (competition.Event, error) {
	return e, nil
}
func (fakeCatalog) SaveMatch(_ context.Context, m competition.Match) (competition.Match, error) {
	return m, nil
}

type fakeSubs struct{}

func (fakeSubs) Subscribe(_ context.Context, s subscription.EventSubscription) (subscription.EventSubscription, error) {
	return s, nil
}
func (fakeSubs) Unsubscribe(context.Context, common.ChatID, common.EventID) error { return nil }
func (fakeSubs) UnsubscribeIfCurrent(context.Context, common.ChatID, common.EventID, time.Time) (bool, error) {
	return false, nil
}
func (fakeSubs) ManagedSubscriptions(context.Context, common.ChatID) ([]subscription.EventSubscription, error) {
	return nil, nil
}
func (fakeSubs) ArchiveFinished(context.Context, common.ChatID, []subscription.EventSubscription) ([]common.EventID, error) {
	return nil, nil
}
func (fakeSubs) SubscribedChats(context.Context, common.EventID) ([]common.ChatID, error) {
	return nil, nil
}
func (fakeSubs) ActiveEventIDs(context.Context) ([]common.EventID, error) { return nil, nil }
func (fakeSubs) Subscriptions(context.Context, common.ChatID) ([]subscription.EventSubscription, error) {
	return nil, nil
}

type fakeScoring struct{}

func (fakeScoring) AvailableMonths(context.Context, common.ChatID) ([]scoring.StatsMonth, error) {
	return nil, nil
}
func (fakeScoring) AvailableEventIDs(context.Context, common.ChatID) ([]common.EventID, error) {
	return nil, nil
}
func (fakeScoring) ReplaceAwards(context.Context, common.PollID, []scoring.Award) error { return nil }
func (fakeScoring) Leaderboard(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return nil, nil
}
func (fakeScoring) MedalCounts(context.Context, common.ChatID) (map[common.UserID]scoring.MedalCount, error) {
	return nil, nil
}
func (fakeScoring) AwardMedals(context.Context, common.ChatID, common.EventID, []scoring.UserStanding, time.Time) error {
	return nil
}
func (fakeScoring) EventCompletion(context.Context, common.ChatID, common.EventID) (scoring.EventCompletion, bool, error) {
	return scoring.EventCompletion{}, false, nil
}
func (fakeScoring) MarkEventCompleted(context.Context, common.ChatID, common.EventID, scoring.EventCompletion, time.Time) error {
	return nil
}
func (fakeScoring) LockEventCompletion(context.Context, common.ChatID, common.EventID) error {
	return nil
}
func (fakeScoring) AvailableUserMonths(context.Context, common.UserID) ([]scoring.StatsMonth, error) {
	return nil, nil
}
func (fakeScoring) UserStats(context.Context, common.UserID, scoring.StatsPeriod) (*scoring.UserStanding, error) {
	return nil, nil
}
func (fakeScoring) UserChatStats(context.Context, common.UserID) ([]scoring.UserChatStanding, error) {
	return nil, nil
}

// A genuinely unexpected error (not chat.ErrAccessDenied, not a
// validationError — a DB outage, say) must still reach the user as a
// generic reply instead of leaving a tapped button/typed command looking
// like it silently did nothing, but the original error must still
// propagate afterward so the caller's retry/dedup-release logic still
// fires.
func TestHandleCommandError_UnexpectedErrorGetsAGenericReplyButStillPropagates(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU}

	original := errors.New("database is on fire")
	err := handler.handleCommandError(context.Background(), settings, nil, original)

	if !errors.Is(err, original) {
		t.Fatalf("expected the original error to still propagate, got %v", err)
	}
	if !strings.Contains(lastText(*calls), ru(t, "error.generic")) {
		t.Fatalf("expected a generic error reply sent to the user, got %q", lastText(*calls))
	}
}

// --- test setup ---

func newTestHandler(t *testing.T, server *httptest.Server) (*UpdateHandler, *fakeChats) {
	t.Helper()
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	chats := newFakeChats()
	authz := chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})

	return &UpdateHandler{
		Dedup:            newFakeDedup(),
		Chats:            chats,
		Authorization:    authz,
		PendingApprovals: newFakePendingApprovals(),
		Catalog:          fakeCatalog{},
		Subscriptions:    fakeSubs{},
		Scoring:          fakeScoring{},
		Texts:            texts,
		Client:           client,
		Clock:            common.SystemUTCClock(),
		Log:              slog.Default(),
	}, chats
}

func newRecordingServer(t *testing.T) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var calls []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["__method"] = strings.TrimPrefix(r.URL.Path, "/bottest-token/")
		calls = append(calls, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	return server, &calls
}

func TestWebhook_RejectsMissingOrWrongSecret(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	webhook := NewWebhookHandler(Config{WebhookSecret: "correct-secret-value"}, handler)

	req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(`{"update_id":1}`))
	rec := httptest.NewRecorder()
	webhook.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing secret: status = %d, want 401", rec.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(`{"update_id":1}`))
	req2.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong")
	rec2 := httptest.NewRecorder()
	webhook.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: status = %d, want 401", rec2.Code)
	}
}

type unavailableWebhookDedup struct{ *fakeDedup }

func (d unavailableWebhookDedup) Begin(context.Context, int64, *time.Time) (common.UpdateLease, error) {
	return common.UpdateLease{}, errors.New("database unavailable")
}

func TestWebhookLogsProcessingFailureWithoutLoggingPayload(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	handler.Dedup = unavailableWebhookDedup{newFakeDedup()}
	var logs bytes.Buffer
	handler.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	webhook := NewWebhookHandler(Config{WebhookSecret: "private-webhook-secret"}, handler)
	req := httptest.NewRequest(http.MethodPost, "/telegram/webhook",
		strings.NewReader(`{"update_id":42,"message":{"text":"private-message-body"}}`))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "private-webhook-secret")
	response := httptest.NewRecorder()
	webhook.ServeHTTP(response, req)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", response.Code)
	}
	output := logs.String()
	if !strings.Contains(output, `"stage":"claim"`) || strings.Contains(output, "database unavailable") || strings.Contains(output, "telegramUpdateId") {
		t.Fatalf("unexpected webhook failure metadata")
	}
	if strings.Contains(output, "private-message-body") || strings.Contains(output, "private-webhook-secret") {
		t.Fatal("webhook logged private request data")
	}
}

func TestWebhookRejectsOversizedUpdate(t *testing.T) {
	webhook := NewWebhookHandler(Config{WebhookSecret: "secret"}, nil)
	req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(strings.Repeat("x", 1<<20+1)))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	rec := httptest.NewRecorder()
	webhook.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized update status = %d", rec.Code)
	}
}

func TestWebhook_AcceptsCorrectSecret(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	webhook := NewWebhookHandler(Config{WebhookSecret: "correct-secret-value"}, handler)

	body := `{"update_id":1,"message":{"message_id":1,"chat":{"id":-100,"type":"group"},"from":{"id":7,"first_name":"A"},"text":"/menu"}}`
	req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(body))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "correct-secret-value")
	rec := httptest.NewRecorder()
	webhook.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if len(*calls) == 0 {
		t.Fatal("expected the update to trigger a Bot API call (the /menu reply)")
	}
}

func TestHandleMessage_PrivateChatRepliesAndDoesNotPersistChat(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)

	text := "/menu"
	msg := &Message{MessageID: 1, Chat: Chat{ID: 555, Type: "private"}, From: &User{ID: 555, FirstName: "Alex"}, Text: &text}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if _, ok := chats.settings[555]; ok {
		t.Fatal("expected no chat settings to be persisted for a private chat")
	}
	if len(*calls) != 1 {
		t.Fatalf("expected exactly one sendMessage call, got %d", len(*calls))
	}
	// Locale is hardcoded to RU for the private statistics UI.
	if text := recordedText((*calls)[0]); !strings.Contains(text, ru(t, "private.cabinet_choose")) {
		t.Fatalf("unexpected private stats reply = %q", text)
	}
}

func TestHandleMessage_MenuCommandSendsMenuAndPersistsChat(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)

	text := "/menu"
	title := "My Chat"
	msg := &Message{MessageID: 1, Chat: Chat{ID: -100, Type: "group", Title: &title}, Text: &text}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if s, ok := chats.settings[-100]; !ok || s.Title != "My Chat" {
		t.Fatalf("expected chat settings to be persisted with title 'My Chat', got %+v", s)
	}
	if len(*calls) != 1 || (*calls)[0]["reply_markup"] == nil {
		t.Fatalf("expected one sendMessage call with a keyboard, got %+v", *calls)
	}
}

func TestHandleMessage_EventsCommandRequiresTwoCharacters(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	text := "/events a"
	msg := &Message{MessageID: 1, Chat: Chat{ID: -100, Type: "group"}, From: &User{ID: 7, FirstName: "Admin"}, Text: &text}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("expected exactly one reply, got %d", len(*calls))
	}
	// New chats default to RU; too-short a query reuses the search hint text.
	body := recordedText((*calls)[0])
	if !strings.Contains(body, ru(t, "events.search_hint")) {
		t.Fatalf("reply text = %q", body)
	}
}

func TestHandleMessage_ModeratorAddRequiresReply(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	// This handler's fakeMembership always returns MEMBER, so
	// RequireTelegramAdmin fails first — swap in an admin membership to
	// reach the "must reply" validation branch.
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})

	text := "/moderator add"
	from := User{ID: 1, FirstName: "Admin"}
	msg := &Message{MessageID: 1, Chat: Chat{ID: -100, Type: "group"}, Text: &text, From: &from}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	body := recordedText((*calls)[len(*calls)-1])
	if !strings.Contains(body, ru(t, "error.generic")) {
		t.Fatalf("expected the generic error reply for a missing reply-target, got %q", body)
	}
}

func TestHandleCallback_UnknownDataRepliesExpiredAndAnswers(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: common.ChatID{Value: -100}, Title: "C", Locale: common.LocaleEN, Timezone: chat.DefaultTimezone, Active: true})

	data := "unknown:thing"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "A"}, Message: &Message{Chat: Chat{ID: -100, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}

	// An unknown/stale callback gets a toast (answerCallbackQuery with
	// text), not a new chat message — the origin message could be anything
	// (including an old notification), so editing or messaging it isn't
	// safe, but a toast is always a harmless no-op.
	if len(*calls) != 1 || (*calls)[0]["__method"] != "answerCallbackQuery" {
		t.Fatalf("expected exactly one answerCallbackQuery call, got %+v", *calls)
	}
	if text := recordedText((*calls)[0]); text != handler.Texts.Get("dashboard.expired", common.LocaleEN) {
		t.Fatalf("expected the expired-callback toast text, got %q", text)
	}
}

func containsAll(haystack []string, needles ...string) bool {
	for _, n := range needles {
		found := false
		for _, h := range haystack {
			if h == n {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestDedup_SkipsDuplicateUpdates(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	text := "/menu"
	update := Update{UpdateID: 42, Message: &Message{MessageID: 1, Chat: Chat{ID: -100, Type: "group"}, Text: &text}}
	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	firstCallCount := len(*calls)
	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != firstCallCount {
		t.Fatalf("expected duplicate update to be skipped, calls went from %d to %d", firstCallCount, len(*calls))
	}
}

// TestHandle_StampsLogsWithTelegramUpdateID verifies every log line emitted
// while processing an update — including ones from deep inside a command
// handler — carries "telegramUpdateId", so a chain of log lines from one
// incoming webhook request can be correlated in production.
func TestHandle_StampsLogsWithTelegramUpdateID(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	var buf bytes.Buffer
	handler.Log = slog.New(slog.NewJSONHandler(&buf, nil))

	// /moderator add without a reply-target triggers handleCommandError's
	// warning log — a deep, non-obvious call site to verify gets stamped.
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	text := "/moderator add"
	from := User{ID: 1, FirstName: "Admin"}
	update := Update{UpdateID: 777, Message: &Message{MessageID: 1, Chat: Chat{ID: -100, Type: "group"}, Text: &text, From: &from}}

	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(buf.String(), `"telegramUpdateId":777`) {
		t.Fatalf("expected every log line to carry telegramUpdateId=777, got:\n%s", buf.String())
	}
}

func (f *fakeChats) SetDMReachable(_ context.Context, userID common.UserID, reachable bool) error {
	f.reachable[userID.Value] = reachable
	return nil
}
func (f *fakeChats) FilterDMReachable(_ context.Context, userIDs []common.UserID) ([]common.UserID, error) {
	var out []common.UserID
	for _, id := range userIDs {
		if f.reachable[id.Value] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (f *fakeChats) PrefersHLTVLogos(context.Context, common.UserID) (bool, error) { return false, nil }

func (f *fakeChats) SetPrefersHLTVLogos(context.Context, common.UserID, bool) error { return nil }

func TestWebhookAcknowledgesExpiredEphemeralCommandAndProcessesNextUpdate(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	webhook := NewWebhookHandler(Config{WebhookSecret: "secret"}, handler)
	ephemeralID := int64(192959924)
	text := "/menu"
	update := Update{UpdateID: 1, Message: &Message{MessageID: 0, Date: handler.Clock.Now().Add(-16 * time.Second).Unix(), EphemeralMessageID: &ephemeralID, Chat: Chat{ID: -100, Type: "supergroup"}, From: &User{ID: 7}, Text: &text}}
	send := func(update Update) {
		t.Helper()
		body, err := json.Marshal(update)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", bytes.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		rec := httptest.NewRecorder()
		webhook.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("webhook returned %d", rec.Code)
		}
	}
	send(update)
	send(update)
	if len(*calls) != 0 {
		t.Fatalf("expired command retried Telegram replies: %+v", *calls)
	}
	update.UpdateID = 2
	update.Message.Date = handler.Clock.Now().Unix()
	send(update)
	if len(*calls) == 0 {
		t.Fatal("fresh ephemeral command was dropped")
	}
}
