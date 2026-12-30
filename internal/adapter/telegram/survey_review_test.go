package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type reviewedSurveys struct {
	historySurveys
	trial              surveyResult
	kind               string
	retries, confirmed int
	duplicate          bool
	message            int64
	poll               string
}

func (s *reviewedSurveys) SurveyDeliveries(_ context.Context, id common.ChatID, token string, limit, offset int) ([]common.OutboxMessage, error) {
	s.reads++
	if id != s.id || offset > 0 || s.retries+s.confirmed != 0 || token != "" && token != s.trial.Attempt {
		return nil, nil
	}
	raw, err := json.Marshal(s.trial)
	if err != nil {
		return nil, err
	}
	e := common.OutboxMessage{Type: s.kind, Payload: string(raw)}
	if s.duplicate && limit > 1 {
		return []common.OutboxMessage{e, e}, nil
	}
	return []common.OutboxMessage{e}, nil
}

func (s *reviewedSurveys) RetrySurveyDelivery(_ context.Context, id common.ChatID, token string) (bool, error) {
	if id != s.id || token != s.trial.Attempt {
		return false, nil
	}
	s.retries++
	return true, nil
}

func (s *reviewedSurveys) ConfirmSurveyDelivery(_ context.Context, id common.ChatID, token string, msg int64, pollID string, closeDate int64) (bool, error) {
	if id != s.id || token != s.trial.Attempt || msg <= 0 {
		return false, nil
	}
	s.confirmed++
	s.message, s.poll = msg, pollID
	return true, nil
}

func newReviewStore(id common.ChatID, now time.Time) *reviewedSurveys {
	topic := int64(9)
	total := 3
	return &reviewedSurveys{historySurveys: historySurveys{id: id}, kind: "telegram.settings-survey-result", trial: surveyResult{
		Attempt: uuid.NewString(), AttemptAt: now, ChatID: id.Value, Topic: &topic, MessageID: 18, Question: "Choose <&>", Options: []string{"A", "B"}, Counts: []int{1, 2}, TotalVoters: &total,
	}}
}

func TestSurveyReviewRequiresPrivateAdminAndCurrentAttempt(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	now := time.Now().UTC()
	h.Clock = common.FixedClock(now)
	store := newReviewStore(s.ChatID, now)
	h.Outbox = store
	actor := common.UserID{Value: 42}
	cb := &CallbackQuery{ID: "test", From: User{ID: actor.Value}, Message: &Message{MessageID: 55, Chat: Chat{ID: s.ChatID.Value, Type: "supergroup"}}}
	run := func(key string) error { _, err := h.routeCallback(t.Context(), cb, s, key); return err }
	page := surveyIssuePageData(setupAll, 0)
	token := compactUUID(uuid.MustParse(store.trial.Attempt))
	show, redo := "ask:show:8191:"+token, "ask:redo:8191:"+token
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	if !errors.Is(run(page), chat.ErrAccessDenied) {
		t.Fatal("group received private delivery questions")
	}
	cb.Message.Chat = Chat{ID: 43, Type: "private"}
	if !errors.Is(run(show), chat.ErrAccessDenied) {
		t.Fatal("another user saw a delivery")
	}
	cb.Message.Chat.ID = actor.Value
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	if !errors.Is(run(redo), chat.ErrAccessDenied) || store.reads != 0 || store.retries != 0 {
		t.Fatal("former administrator got access")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleOwner})
	for _, action := range []string{surveyPageData(setupAll, 0), page, show, redo} {
		if err := run(action); err != nil {
			t.Fatal(err)
		}
	}
	keys, links := findKeyboardButtons(*calls)
	all := strings.Join(keys, " ")
	if !strings.Contains(all, page) || !strings.Contains(all, show) || strings.Contains(all, redo) || !strings.Contains(strings.Join(links, " "), "/883/9/18") || store.retries != 0 {
		t.Fatal("missing review link or premature retry")
	}
	if !strings.Contains(stringValue((*calls)[1]["text"]), "Choose &lt;&amp;&gt;") {
		t.Fatal("question not escaped")
	}
	menu := common.MenuAction{ChatID: &s.ChatID.Value, Callback: chatScope(s.ChatID).prefix() + show}
	before := len(*calls)
	preview, err := h.Menu(t.Context(), actor, s.Locale, menu)
	rendered, _ := json.Marshal(preview)
	if err != nil || len(*calls) != before || !strings.Contains(string(rendered), "/survey_result") || strings.Contains(string(rendered), redo) {
		t.Fatal("unsafe review in Mini App", err)
	}
	h.Clock = common.FixedClock(now.Add(5 * time.Minute))
	preview, err = h.Menu(t.Context(), actor, s.Locale, menu)
	rendered, _ = json.Marshal(preview)
	if err != nil || len(*calls) != before || !strings.Contains(string(rendered), redo) || store.retries != 0 {
		t.Fatal("Mini App did not show a read-only preview", err)
	}
	if err := run(show); err != nil {
		t.Fatal(err)
	}
	keys, _ = findKeyboardButtons(*calls)
	if !strings.Contains(strings.Join(keys, " "), redo) || len(chatScope(common.ChatID{Value: -9223372036854775808}).prefix()+redo) > callbackDataLimit {
		t.Fatal("retry missing or too long")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	if !errors.Is(run(redo), chat.ErrAccessDenied) || store.retries != 0 {
		t.Fatal("role not rechecked")
	}
	menu.Callback = chatScope(s.ChatID).prefix() + redo
	if _, err := h.Menu(t.Context(), actor, s.Locale, menu); !errors.Is(err, chat.ErrAccessDenied) || store.retries != 0 {
		t.Fatal("Mini App skipped role check")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	for _, action := range []string{"ask:redo:0:" + compactUUID(uuid.New()), redo, redo} {
		if err := run(action); err != nil {
			t.Fatal(err)
		}
	}
	if store.retries != 1 {
		t.Fatal("stale confirmation replayed")
	}
}

func TestSurveyDeliveryRecognizesOnlyOriginalBotMessage(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	h.BotID = 1234
	now := time.Now().UTC()
	store := newReviewStore(s.ChatID, now)
	h.Outbox = store
	group := Chat{ID: s.ChatID.Value, Type: "supergroup"}
	label := plainCardText(store.trial.summaryText(h.Texts, common.LocaleEN))
	valid := Message{From: &User{ID: h.BotID}, Chat: group, Date: now.Unix(), MessageID: 51, MessageThreadID: store.trial.Topic, Text: &label}
	reject := func(msg Message) {
		t.Helper()
		ok, err := h.recoverSurveyDelivery(t.Context(), &msg, s)
		if ok || err != nil || store.confirmed > 0 {
			t.Fatal("unrelated message confirmed")
		}
	}
	for _, change := range []func(*Message){
		func(m *Message) { m.Date -= 10 },
		func(m *Message) { m.Date += 125 },
		func(m *Message) { m.Chat.ID-- },
		func(m *Message) { m.From = &User{ID: 777} },
		func(m *Message) { m.From = nil },
		func(m *Message) { m.ForwardOrigin = &struct{}{} },
		func(m *Message) { m.MessageThreadID = nil },
		func(m *Message) { wrong := "other"; m.Text = &wrong },
	} {
		bad := valid
		change(&bad)
		reject(bad)
	}
	store.duplicate = true
	reject(valid)
	store.duplicate = false
	msg := &Message{From: &User{ID: 42}, Chat: group, ReplyToMessage: &valid, MessageThreadID: valid.MessageThreadID}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	if !errors.Is(h.recoverSurvey(t.Context(), msg, s), chat.ErrAccessDenied) || store.confirmed > 0 {
		t.Fatal("member restored delivery")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	if err := h.recoverSurvey(t.Context(), msg, s); err != nil || store.confirmed != 1 || store.message != 51 || store.poll != "" || len(*calls) != 0 {
		t.Fatal("summary was not linked silently", err)
	}
	store.confirmed = 0
	store.kind = "telegram.setup-survey"
	anonymous := true
	valid.Text = nil
	valid.Poll = &ElectionPoll{Anonymous: &anonymous, Question: store.trial.Question, ID: "registered", Kind: "regular", CloseDate: now.Add(24 * time.Hour).Unix(), Options: []ElectionOption{{Text: "A"}, {Text: "B"}}}
	for _, change := range []func(*ElectionPoll){
		func(p *ElectionPoll) { p.Anonymous = nil },
		func(p *ElectionPoll) { p.Kind = "quiz" },
		func(p *ElectionPoll) { p.Multiple = true },
		func(p *ElectionPoll) { p.Question = "Other" },
		func(p *ElectionPoll) { p.CloseDate = 0 },
		func(p *ElectionPoll) { p.CloseDate += 1800 },
		func(p *ElectionPoll) { p.Options = []ElectionOption{{Text: "B"}, {Text: "A"}} },
	} {
		bad := valid
		poll := *valid.Poll
		change(&poll)
		bad.Poll = &poll
		reject(bad)
	}
	if err := h.recoverSurvey(t.Context(), msg, s); err != nil || store.confirmed != 1 || store.poll != "registered" || len(*calls) != 0 {
		t.Fatal("poll was not linked silently", err)
	}
}

type surveyDeadLetters struct {
	common.DeadLetterStore
	total int
}

func (d surveyDeadLetters) DeadLetters(context.Context) ([]common.DeadLetterGroup, error) {
	return []common.DeadLetterGroup{{EventType: "telegram.setup-survey", Unconfirmed: 1, Count: d.total, LastError: "survey_unconfirmed"}}, nil
}

func TestSurveyReviewExcludedFromBulkRetry(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	h.TeamMatchOperatorChatIDs = []int64{1}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		for _, total := range []int{1, 2} {
			h.DeadLetters = surveyDeadLetters{total: total}
			before := len(*calls)
			if err := h.outboxStatusView(t.Context(), sendTarget(common.ChatID{Value: 1}, nil), common.UserID{Value: 1}, locale); err != nil {
				t.Fatal(err)
			}
			keys, _ := findKeyboardButtons((*calls)[before:])
			if strings.Contains(strings.Join(keys, " "), "ops:outbox:confirm") != (total > 1) || !strings.Contains(stringValue((*calls)[before]["text"]), h.Texts.Get("outbox.survey_review", locale, 1)) {
				t.Fatal("wrong review count or replay button")
			}
		}
		for _, kind := range []string{"survey_retry", "survey_delivery", "survey_recovery", "setup_survey", "election_recovery"} {
			if label := h.Texts.Get(historyKindKey(kind), locale); label == "" || label == historyKindKey(kind) {
				t.Fatal("missing history label")
			}
		}
	}
}

type reviewedQueue struct {
	surveyDeadLetters
	applied int
}

func (q *reviewedQueue) ReplayPreview(context.Context) (int, string, error) {
	return 1, strings.Repeat("a", 32), nil
}
func (q *reviewedQueue) ReplayReviewed(_ context.Context, rev string) (int, error) {
	if rev != strings.Repeat("a", 32) || q.applied != 0 {
		return 0, nil
	}
	q.applied++
	return 1, nil
}

func TestOutboxAlertAndScopedReplay(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	q := &reviewedQueue{surveyDeadLetters: surveyDeadLetters{total: 2}}
	h.DeadLetters = q
	h.TeamMatchOperatorChatIDs = []int64{1}
	open := func(data string) string {
		*calls = nil
		if err := h.handleCallback(t.Context(), teamMatchPrivateCB(1, data)); err != nil {
			t.Fatal(err)
		}
		keys, _ := findKeyboardButtons(*calls)
		return strings.Join(keys, " ")
	}
	if !strings.Contains(open("hub:outbox"), "ops:outbox:confirm") {
		t.Fatal("published alert")
	}
	apply := "ops:retry:" + strings.Repeat("a", 32)
	if !strings.Contains(open("ops:outbox:confirm"), apply) || len(apply) > callbackDataLimit {
		t.Fatal("missing review")
	}
	h.TeamMatchOperatorChatIDs = nil
	open(apply)
	if q.applied != 0 {
		t.Fatal("removed operator")
	}
	h.TeamMatchOperatorChatIDs = []int64{1}
	open(apply)
	open(apply)
	if q.applied != 1 {
		t.Fatal("duplicate replay")
	}
}
