package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
)

type electionRecorder struct {
	election.Store
	ballot election.Ballot
	writes int
}

func (r *electionRecorder) FindByPollID(_ context.Context, id string) (*election.Ballot, error) {
	if id != r.ballot.PollID {
		return nil, nil
	}
	b := r.ballot
	return &b, nil
}
func (r *electionRecorder) CloseBallot(_ context.Context, id string, counts []int) (bool, error) {
	r.writes++
	if id != r.ballot.PollID || r.ballot.Closed {
		return false, nil
	}
	r.ballot.Closed = true
	r.ballot.Counts = counts
	return true, nil
}

func ballotFixture(t *testing.T) (election.Ballot, ElectionPoll) {
	t.Helper()
	var poll ElectionPoll
	if err := json.Unmarshal([]byte(`{"id":"ballot","is_closed":true,"total_voter_count":3,"options":[{"text":"B · Test","voter_count":2},{"text":"A · Test","voter_count":1}]}`), &poll); err != nil {
		t.Fatal(err)
	}
	b := election.Ballot{ChatID: -111, Year: 2026, Round: 2, PollID: "ballot", MessageID: 42, Candidates: []election.Candidate{{Name: "Test", UserID: 1}, {Name: "Test", UserID: 2}}}
	return b, poll
}

func TestAnnualPollRequiresVerifiedTotalsOnWebhook(t *testing.T) {
	b, p := ballotFixture(t)
	recorder := &electionRecorder{ballot: b}
	h := &UpdateHandler{Elections: recorder}
	for _, change := range []func(*ElectionPoll){
		func(p *ElectionPoll) { p.IsClosed = false },
		func(p *ElectionPoll) { p.TotalVoterCount = nil },
		func(p *ElectionPoll) { p.Options[1].VoterCount = nil },
		func(p *ElectionPoll) { *p.TotalVoterCount = 4 },
		func(p *ElectionPoll) { p.Options[0].Text = "B · Other" },
		func(p *ElectionPoll) { p.Options[0].Text = p.Options[1].Text },
		func(p *ElectionPoll) { p.Multiple = true },
		func(p *ElectionPoll) { p.Options = p.Options[:1] },
		func(p *ElectionPoll) { p.ID = "other" },
	} {
		_, copyPoll := ballotFixture(t)
		change(&copyPoll)
		if err := h.observePollUpdate(t.Context(), Update{Poll: &copyPoll}); err != nil {
			t.Fatal(err)
		}
	}
	if recorder.writes != 0 {
		t.Fatal("unverified result recorded")
	}
	for range 2 {
		if err := h.observePollUpdate(t.Context(), Update{Poll: &p}); err != nil {
			t.Fatal(err)
		}
	}
	if recorder.writes != 1 || !slices.Equal(recorder.ballot.Counts, []int{1, 2}) || election.Leaders(recorder.ballot)[0].UserID != 2 {
		t.Fatal("candidate mapping or idempotency lost")
	}
}

func TestAnnualStopPollValidatesResult(t *testing.T) {
	for _, valid := range []bool{false, true} {
		b, p := ballotFixture(t)
		if !valid {
			*p.Options[1].VoterCount = 0
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": p})
		}))
		h, _ := newTestHandler(t, srv)
		g := &ElectionGateway{Client: h.Client}
		counts, err := g.CloseElection(t.Context(), b)
		srv.Close()
		if valid && (err != nil || !slices.Equal(counts, []int{1, 2})) || !valid && (err == nil || counts != nil) {
			t.Fatalf("unexpected stopPoll result, valid=%v", valid)
		}
	}
}

func TestOnlyAdminCanRecoverAnnualBallotInOriginalChat(t *testing.T) {
	b, p := ballotFixture(t)
	recorder := &electionRecorder{ballot: b}
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.Outbox = &surveyCapture{}
	h.Elections = recorder
	s := chat.Settings{ChatID: common.ChatID{Value: b.ChatID}, Active: true, Locale: common.LocaleRU, Timezone: "UTC"}
	if _, err := chats.Save(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	group := Chat{ID: b.ChatID, Type: "supergroup"}
	topic := int64(17)
	msg := &Message{From: &User{ID: 99}, Chat: group, ReplyToMessage: &Message{Chat: group, MessageID: b.MessageID, Poll: &p}}
	if err := h.recoverSurvey(t.Context(), msg, s); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatalf("non-admin: %v", err)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	for _, reply := range []*Message{{Chat: group, MessageID: b.MessageID, MessageThreadID: &topic}, {Chat: group, MessageID: b.MessageID + 1}, {Chat: Chat{ID: b.ChatID - 1}, MessageID: b.MessageID}} {
		if added, err := h.closeAnnualPoll(t.Context(), p, reply); added || err != nil {
			t.Fatal("unrelated reply matched")
		}
	}
	*p.TotalVoterCount = 0
	for _, o := range p.Options {
		*o.VoterCount = 0
	}
	if err := h.recoverSurvey(t.Context(), msg, s); err != nil {
		t.Fatal(err)
	}
	if recorder.writes != 1 || !slices.Equal(recorder.ballot.Counts, []int{0, 0}) || len(election.Leaders(recorder.ballot)) != 0 {
		t.Fatal("confirmed empty vote was lost")
	}
}
