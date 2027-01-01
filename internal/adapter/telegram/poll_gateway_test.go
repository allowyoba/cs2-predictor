package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

// --- composePollQuestion / formatTeamRecord ---

func TestComposePollQuestion_BothRecords(t *testing.T) {
	got := composePollQuestion("G2", "2–1", "5star", "1–1")
	if want := "G2 (2–1) · 5star (1–1)"; got != want {
		t.Fatalf("composePollQuestion = %q, want %q", got, want)
	}
}

func TestComposePollQuestion_OneRecordMissingOmitsItsParentheses(t *testing.T) {
	if got, want := composePollQuestion("G2", "", "5star", "1–1"), "G2 · 5star (1–1)"; got != want {
		t.Fatalf("composePollQuestion = %q, want %q", got, want)
	}
	if got, want := composePollQuestion("G2", "2–1", "5star", ""), "G2 (2–1) · 5star"; got != want {
		t.Fatalf("composePollQuestion = %q, want %q", got, want)
	}
}

func TestComposePollQuestion_BothRecordsMissing(t *testing.T) {
	if got, want := composePollQuestion("G2", "", "5star", ""), "G2 · 5star"; got != want {
		t.Fatalf("composePollQuestion = %q, want %q", got, want)
	}
}

func TestComposePollQuestion_TruncatesExtremelyLongNames(t *testing.T) {
	long := strings.Repeat("Very Long Team Name ", 20)
	got := composePollQuestion(long, "2–1", long, "1–1")
	if n := len([]rune(got)); n > telegramPollQuestionLimit {
		t.Fatalf("question is %d runes, over the %d limit", n, telegramPollQuestionLimit)
	}
}

func TestFormatTeamRecord(t *testing.T) {
	if got, want := formatTeamRecord(competition.TeamBalance{Wins: 2, Losses: 1}), "2–1"; got != want {
		t.Fatalf("formatTeamRecord = %q, want %q", got, want)
	}
	if got, want := formatTeamRecord(competition.TeamBalance{Wins: 2, Losses: 1, Draws: 1}), "2–1–1"; got != want {
		t.Fatalf("formatTeamRecord (with a draw) = %q, want %q", got, want)
	}
	if got := formatTeamRecord(competition.TeamBalance{}); got != "" {
		t.Fatalf("formatTeamRecord (no games) = %q, want empty", got)
	}
}

// --- composePollDescription ---

func TestComposePollDescription_FullExampleMatchesSpec(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "FISSURE PLAYGROUND Season 3 2026", "Group A", "BO3", "10.09", "15:00 MSK", "#8 (1723) · #121 (867)", "30.08", "", "", "", "")
	want := "🏆 FISSURE PLAYGROUND Season 3 2026\n" +
		"🎯 Group A · BO3\n" +
		"🕒 10.09 · 15:00 MSK\n" +
		"📈 VRS: #8 (1723) · #121 (867)\n" +
		"🕓 Обновлено: 30.08"
	if got != want {
		t.Fatalf("composePollDescription = %q, want %q", got, want)
	}
}

func TestComposePollDescription_MissingStageKeepsOnlyFormat(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "Major", "", "BO3", "", "", "", "", "", "", "", "")
	if want := "🏆 Major\n🎯 BO3"; got != want {
		t.Fatalf("composePollDescription = %q, want %q", got, want)
	}
}

func TestComposePollDescription_MissingFormatKeepsOnlyStage(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "Major", "Group A", "", "", "", "", "", "", "", "", "")
	if want := "🏆 Major\n🎯 Group A"; got != want {
		t.Fatalf("composePollDescription = %q, want %q", got, want)
	}
}

func TestComposePollDescription_MissingStageAndFormatOmitsTheWholeLine(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "Major", "", "", "", "", "", "", "", "", "", "")
	if strings.Contains(got, "🎯") {
		t.Fatalf("expected no 🎯 line when both stage and format are missing, got %q", got)
	}
}

func TestComposePollDescription_MissingTournamentOmitsItsLine(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "", "Group A", "BO3", "", "", "", "", "", "", "", "")
	if strings.Contains(got, "🏆") {
		t.Fatalf("expected no 🏆 line when the tournament name is empty, got %q", got)
	}
}

func TestComposePollDescription_MissingDateTimeOmitsItsLine(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "Major", "", "", "", "", "", "", "", "", "", "")
	if strings.Contains(got, "🕒") {
		t.Fatalf("expected no 🕒 line when date/time are both empty, got %q", got)
	}
}

func TestComposePollDescription_MissingVRSOmitsItsLine(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "Major", "", "", "", "", "", "", "", "", "", "")
	if strings.Contains(got, "VRS") {
		t.Fatalf("expected no VRS line when the caller passed an empty vrsLine, got %q", got)
	}
}

func TestComposePollDescription_EverythingEmptyProducesEmptyString(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	if got := composePollDescription(texts, common.LocaleRU, "", "", "", "", "", "", "", "", "", "", ""); got != "" {
		t.Fatalf("composePollDescription = %q, want empty", got)
	}
}

func TestComposePollDescription_IncludesFormAndH2HAfterVRS(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "", "", "", "", "", "#1 (1993) · #3 (1908)", "", "", "", "4–1 · 3–2", "6–4")
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 lines (VRS, form, H2H), got %v", lines)
	}
	if !strings.Contains(lines[0], "VRS") || !strings.Contains(lines[1], "4–1") || !strings.Contains(lines[2], "6–4") {
		t.Fatalf("unexpected line order/content: %v", lines)
	}
}

// No leading/trailing blank lines, and no blank line ever appears between
// two present blocks — every "\n" in the result separates two real lines.
func TestComposePollDescription_NoBlankLines(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	got := composePollDescription(texts, common.LocaleRU, "Major", "Group A", "BO3", "10.09", "15:00 MSK", "#1 (1993) · #3 (1908)", "", "", "", "4–1 · 3–2", "6–4")
	if strings.HasPrefix(got, "\n") || strings.HasSuffix(got, "\n") {
		t.Fatalf("expected no leading/trailing newline, got %q", got)
	}
	if strings.Contains(got, "\n\n") {
		t.Fatalf("expected no blank line between blocks, got %q", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.TrimSpace(line) == "" {
			t.Fatalf("expected no blank line in %q", got)
		}
	}
}

// --- formatRankingCombined / formatRankingSide ---

func TestFormatRankingCombined_BothTeamsRankedAndPointed(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	first, second := common.NewTeamID(), common.NewTeamID()
	firstRank, secondRank := 8, 121
	firstPoints, secondPoints := 1723, 867
	rankings := map[common.TeamID]enrichment.TeamRanking{
		first:  {TeamID: first, GlobalRank: &firstRank, Points: &firstPoints},
		second: {TeamID: second, GlobalRank: &secondRank, Points: &secondPoints},
	}
	got := formatRankingCombined(texts, common.LocaleEN, rankings, &competition.Team{ID: first}, &competition.Team{ID: second})
	if want := "#8 (1723) · #121 (867)"; got != want {
		t.Fatalf("formatRankingCombined = %q, want %q", got, want)
	}
}

func TestFormatRankingCombined_RankOnlyOmitsParentheses(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	first, second := common.NewTeamID(), common.NewTeamID()
	firstRank, secondRank := 1, 3
	rankings := map[common.TeamID]enrichment.TeamRanking{
		first:  {TeamID: first, GlobalRank: &firstRank},
		second: {TeamID: second, GlobalRank: &secondRank},
	}
	got := formatRankingCombined(texts, common.LocaleEN, rankings, &competition.Team{ID: first}, &competition.Team{ID: second})
	if want := "#1 · #3"; got != want {
		t.Fatalf("formatRankingCombined = %q, want %q", got, want)
	}
}

// If only one team has cached VRS data, the other side must show the
// localized "no data" placeholder rather than being dropped — a bare "#1"
// with no second value would leave the reader unable to tell which team it's
// for.
func TestFormatRankingCombined_OneTeamUnrankedShowsNAForTheOtherSide(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	first, second := common.NewTeamID(), common.NewTeamID()
	firstRank := 1
	rankings := map[common.TeamID]enrichment.TeamRanking{
		first: {TeamID: first, GlobalRank: &firstRank},
	}
	got := formatRankingCombined(texts, common.LocaleEN, rankings, &competition.Team{ID: first}, &competition.Team{ID: second})
	if want := "#1 · N/A"; got != want {
		t.Fatalf("formatRankingCombined = %q, want %q", got, want)
	}
	if strings.Contains(got, "#0") {
		t.Fatalf("expected no #0 placeholder in %q", got)
	}
}

func TestFormatRankingCombined_NeitherTeamRankedOmitsLine(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	first, second := common.NewTeamID(), common.NewTeamID()
	if got := formatRankingCombined(texts, common.LocaleEN, nil, &competition.Team{ID: first}, &competition.Team{ID: second}); got != "" {
		t.Fatalf("formatRankingCombined = %q, want empty (line omitted)", got)
	}
}

func TestFormatRankingCombined_NilTeamOmitsLine(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	rank := 1
	teamID := common.NewTeamID()
	rankings := map[common.TeamID]enrichment.TeamRanking{teamID: {TeamID: teamID, GlobalRank: &rank}}
	if got := formatRankingCombined(texts, common.LocaleEN, rankings, &competition.Team{ID: teamID}, nil); got != "" {
		t.Fatalf("formatRankingCombined = %q, want empty when a side of the match is unknown", got)
	}
}

func TestPollHistoryUsesLocalResultsPerSide(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	local := competition.MatchFacts{
		FirstForm:  competition.TeamBalance{Wins: 1, Draws: 2},
		SecondForm: competition.TeamBalance{Losses: 2},
		HeadToHead: competition.TeamBalance{Draws: 1},
	}
	for _, tt := range []struct {
		name           string
		facts          competition.MatchFacts
		form, meetings string
	}{
		{"missing first", competition.MatchFacts{SecondForm: competition.TeamBalance{Wins: 3, Losses: 2}}, "— · 3–2", ""},
		{"missing second", competition.MatchFacts{FirstForm: competition.TeamBalance{Wins: 4, Losses: 1}}, "4–1 · —", ""},
		{"no results", competition.MatchFacts{}, "", ""},
		{"local", local, "1–0 (+2 нич.) · 0–2", "0–0 (+1 нич.)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			form, meetings := pollHistory(texts, common.LocaleRU, tt.facts)
			if form != tt.form || meetings != tt.meetings {
				t.Fatalf("form %q, H2H %q", form, meetings)
			}
		})
	}
	form, h2h := pollHistory(texts, common.LocaleEN, local)
	if form != "1–0 (+2 D) · 0–2" || h2h != "0–0 (+1 D)" {
		t.Fatalf("English form %q, H2H %q", form, h2h)
	}
}

// --- Send() integration tests: exercise the real HTTP payload ---

// fakeRankingRepository is a minimal enrichment.RankingRepository — only
// FindRankings is exercised by PollGateway.Send. Send now queries this
// repository once per configured ranking source (VRS, HLTV): a test that
// only sets rankings gets that same data back regardless of which source
// asked (fine for tests that don't care about per-source scoping); a test
// that needs the two sources to differ sets bySource instead.
type fakeRankingRepository struct {
	rankings map[common.TeamID]enrichment.TeamRanking
	bySource map[enrichment.Source]map[common.TeamID]enrichment.TeamRanking
	err      error
}

func (f *fakeRankingRepository) SaveRanking(context.Context, enrichment.TeamRanking) error {
	return nil
}
func (f *fakeRankingRepository) FindRanking(context.Context, common.TeamID, enrichment.Source) (*enrichment.TeamRanking, error) {
	return nil, nil
}
func (f *fakeRankingRepository) FindRankings(_ context.Context, teamIDs []common.TeamID, source enrichment.Source) (map[common.TeamID]enrichment.TeamRanking, error) {
	if f.err != nil {
		return nil, f.err
	}
	src := f.rankings
	if f.bySource != nil {
		src = f.bySource[source]
	}
	out := map[common.TeamID]enrichment.TeamRanking{}
	for _, id := range teamIDs {
		if r, ok := src[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

// factsCatalog wraps dataCatalog to additionally implement
// competition.MatchFactsCatalog, so Send's per-team tournament record
// lookup has something to find.
type factsCatalog struct {
	*dataCatalog
	facts competition.MatchFacts
}

func (c *factsCatalog) MatchFacts(context.Context, *competition.Match) (competition.MatchFacts, error) {
	return c.facts, nil
}

// sentPoll is the shape of the sendPoll call sendTestPoll captures.
type sentPoll struct {
	question    string
	description string
	closeDate   any // nil if the payload carried no close_date at all
}

// sendTestPoll wires a real PollGateway against a recording HTTP server and
// returns the question/description of the resulting sendPoll call.
func sendTestPoll(t *testing.T, catalog competition.Catalog, enrichmentSources PollEnrichmentSources, firstTeam, secondTeam competition.Team) sentPoll {
	t.Helper()
	return sendTestPollForGame(t, catalog, enrichmentSources, firstTeam, secondTeam, competition.GameCS2)
}

// sendTestPollForGame is sendTestPoll with the tournament's game spelled
// out, for the rules that depend on it.
func sendTestPollForGame(t *testing.T, catalog competition.Catalog, enrichmentSources PollEnrichmentSources,
	firstTeam, secondTeam competition.Team, game competition.GameCode, managed ...bool) sentPoll {
	t.Helper()
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	client := NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	chats := newFakeChats()
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	eventID := common.NewEventID()
	format, err := competition.NewSeriesFormat(competition.BestOf, 3)
	if err != nil {
		t.Fatal(err)
	}
	scheduledAt := time.Now().Add(time.Hour)
	matchID := common.NewMatchID()
	match := competition.Match{
		ID: matchID, EventID: eventID, Format: format, Status: competition.MatchNotStarted,
		FirstTeam: &firstTeam, SecondTeam: &secondTeam, ScheduledAt: &scheduledAt,
	}
	if catalog == nil {
		catalog = &dataCatalog{
			events:           map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: game}},
			unstartedMatches: map[common.EventID][]competition.Match{eventID: {match}},
		}
	} else if base, ok := catalog.(*dataCatalog); ok {
		base.events = map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: game}}
		base.unstartedMatches = map[common.EventID][]competition.Match{eventID: {match}}
	} else if fc, ok := catalog.(*factsCatalog); ok {
		fc.events = map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: game}}
		fc.unstartedMatches = map[common.EventID][]competition.Match{eventID: {match}}
	}

	score, err := competition.NewMatchScore(2, 0)
	if err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: matchID,
		Options: []prediction.Option{{Index: 0, Score: score}},
		Status:  prediction.PollOpen, ClosesAt: scheduledAt,
		BotManagedDeadline: len(managed) > 0 && managed[0],
	}

	gateway := NewPollGateway(client, catalog, chats, texts, slog.Default(), enrichmentSources)
	if _, err := gateway.Send(context.Background(), poll); err != nil {
		t.Fatal(err)
	}

	for _, c := range *calls {
		if c["__method"] == "sendPoll" {
			if c["is_anonymous"] != false || c["allows_multiple_answers"] != false || c["allows_revoting"] != true {
				t.Fatal("match poll must accept a single changeable prediction per user")
			}
			q, _ := c["question"].(string)
			d, _ := c["description"].(string)
			return sentPoll{question: q, description: d, closeDate: c["close_date"]}
		}
	}
	t.Fatal("no sendPoll call recorded")
	return sentPoll{}
}

func TestSend_QuestionIsShortTeamAndRecordOnly(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "G2"}
	second := competition.Team{ID: common.NewTeamID(), Name: "5star"}
	catalog := &factsCatalog{dataCatalog: &dataCatalog{}, facts: competition.MatchFacts{
		FirstEventBalance:  competition.TeamBalance{Wins: 2, Losses: 1},
		SecondEventBalance: competition.TeamBalance{Wins: 1, Losses: 1},
	}}
	sent := sendTestPoll(t, catalog, PollEnrichmentSources{}, first, second)
	if want := "G2 (2–1) · 5star (1–1)"; sent.question != want {
		t.Fatalf("question = %q, want %q", sent.question, want)
	}
}

func TestSend_QuestionNeverContainsTournamentInfo(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	for _, forbidden := range []string{"Major", "🏆", "🎯", "🕒"} {
		if strings.Contains(sent.question, forbidden) {
			t.Fatalf("expected no tournament info in question, found %q in %q", forbidden, sent.question)
		}
	}
	if !strings.Contains(sent.description, "🏆 Major") {
		t.Fatalf("expected the tournament name in description instead, got %q", sent.description)
	}
}

func TestSend_QuestionNeverContainsVRS(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	firstRank, secondRank := 1, 3
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if strings.Contains(sent.question, "VRS") || strings.Contains(sent.question, "#1") {
		t.Fatalf("expected no VRS in question, got %q", sent.question)
	}
	if !strings.Contains(sent.description, "VRS") || !strings.Contains(sent.description, "#1 · #3") {
		t.Fatalf("expected the VRS line in description instead, got %q", sent.description)
	}
}

func TestSend_QuestionNeverContainsHashtags(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	if strings.Contains(sent.question, "#") || strings.Contains(sent.description, "#Major") {
		t.Fatalf("expected no hashtags anywhere, got question=%q description=%q", sent.question, sent.description)
	}
}

func TestSend_DescriptionHasRealNewlinesInTheRightOrder(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	firstRank, secondRank := 1, 3
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)

	if !strings.Contains(sent.description, "\n") {
		t.Fatalf("expected real newlines in description, got %q", sent.description)
	}
	tournamentIdx := strings.Index(sent.description, "🏆")
	stageIdx := strings.Index(sent.description, "🎯")
	timeIdx := strings.Index(sent.description, "🕒")
	vrsIdx := strings.Index(sent.description, "📈")
	if tournamentIdx == -1 || stageIdx == -1 || timeIdx == -1 || vrsIdx == -1 {
		t.Fatalf("expected all four blocks present, got %q", sent.description)
	}
	if tournamentIdx >= stageIdx || stageIdx >= timeIdx || timeIdx >= vrsIdx {
		t.Fatalf("expected block order tournament < stage < time < VRS, got %q", sent.description)
	}
}

func TestSend_VRSTeamNamesNotDuplicated(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	firstRank, secondRank := 1, 3
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	vrsLine := sent.description[strings.Index(sent.description, "📈"):]
	if strings.Contains(vrsLine, "Spirit") || strings.Contains(vrsLine, "NAVI") {
		t.Fatalf("expected no team names in the VRS line, got %q", vrsLine)
	}
}

// VRS order must match the question's team order (first, second) exactly.
func TestSend_VRSOrderMatchesQuestionTeamOrder(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	firstRank, secondRank := 8, 121
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if !strings.Contains(sent.question, "Spirit") || !strings.Contains(sent.question, "NAVI") {
		t.Fatalf("sanity check failed, got question %q", sent.question)
	}
	spiritIdx := strings.Index(sent.question, "Spirit")
	naviIdx := strings.Index(sent.question, "NAVI")
	rank8Idx := strings.Index(sent.description, "#8")
	rank121Idx := strings.Index(sent.description, "#121")
	if spiritIdx > naviIdx {
		t.Fatal("test assumption broken: expected Spirit before NAVI in the question")
	}
	if rank8Idx == -1 || rank121Idx == -1 || rank8Idx > rank121Idx {
		t.Fatalf("expected #8 (Spirit's rank) before #121 (NAVI's rank) in description, got %q", sent.description)
	}
}

func TestSend_MissingRecordOmitsParenthesesNotTheTeam(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "G2"}
	second := competition.Team{ID: common.NewTeamID(), Name: "5star"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	if want := "G2 · 5star"; sent.question != want {
		t.Fatalf("question = %q, want %q (no facts catalog wired, so no record)", sent.question, want)
	}
}

func TestSend_MissingVRSOmitsTheLineCleanly(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	if strings.Contains(sent.description, "VRS") || strings.Contains(sent.description, "📈") {
		t.Fatalf("expected no VRS line when rankings aren't wired, got %q", sent.description)
	}
}

// HLTV is checked against the same enrichment.RankingRepository as VRS, but
// as a wholly independent source (enrichment.SourceHLTV) — one having cached
// data must never leak into, or be conflated with, the other's line.
func TestSend_IncludesHLTVLineIndependentlyFromVRS(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	vrsRank, hltvRank := 1, 5
	rankings := &fakeRankingRepository{bySource: map[enrichment.Source]map[common.TeamID]enrichment.TeamRanking{
		enrichment.SourceValveVRS: {first.ID: {TeamID: first.ID, GlobalRank: &vrsRank}},
		enrichment.SourceHLTV:     {second.ID: {TeamID: second.ID, GlobalRank: &hltvRank}},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if !strings.Contains(sent.description, "📈 VRS") || !strings.Contains(sent.description, "#1 · Н/Д") {
		t.Fatalf("expected the VRS line scoped to its own source only, got %q", sent.description)
	}
	if !strings.Contains(sent.description, "🌐 HLTV") || !strings.Contains(sent.description, "Н/Д · #5") {
		t.Fatalf("expected the HLTV line scoped to its own source only, got %q", sent.description)
	}
}

// TestSend_RankingsUpdatedFooter_SameDateCollapsesToOneLine covers a real
// user-facing request: a cached ranking's freshness matters for how much
// to trust it, shown as one closing footer line rather than repeating a
// "(30.08)" next to every ranking line — when VRS and HLTV synced on the
// same date (the common case), that's a single "🕓 Обновлено: 30.08".
func TestSend_RankingsUpdatedFooter_SameDateCollapsesToOneLine(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	vrsRank, hltvRank := 1, 5
	publishedAt := time.Date(2026, 8, 30, 10, 0, 0, 0, time.UTC)
	rankings := &fakeRankingRepository{bySource: map[enrichment.Source]map[common.TeamID]enrichment.TeamRanking{
		enrichment.SourceValveVRS: {first.ID: {TeamID: first.ID, GlobalRank: &vrsRank, PublishedAt: publishedAt}},
		enrichment.SourceHLTV:     {second.ID: {TeamID: second.ID, GlobalRank: &hltvRank, PublishedAt: publishedAt}},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if !strings.Contains(sent.description, "🕓 Обновлено: 30.08") {
		t.Fatalf("expected a single rankings-updated footer line, got %q", sent.description)
	}
	if strings.Contains(sent.description, "VRS 30.08") || strings.Contains(sent.description, "HLTV 30.08") {
		t.Fatalf("expected the same date to collapse to one bare date, not name each source, got %q", sent.description)
	}
}

// TestSend_RankingsUpdatedFooter_DifferentDatesNamesEachSource covers the
// less common case where VRS and HLTV synced on different days — the
// footer must then say which date belongs to which source rather than
// picking one arbitrarily.
func TestSend_RankingsUpdatedFooter_DifferentDatesNamesEachSource(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	vrsRank, hltvRank := 1, 5
	rankings := &fakeRankingRepository{bySource: map[enrichment.Source]map[common.TeamID]enrichment.TeamRanking{
		enrichment.SourceValveVRS: {first.ID: {TeamID: first.ID, GlobalRank: &vrsRank, PublishedAt: time.Date(2026, 8, 30, 10, 0, 0, 0, time.UTC)}},
		enrichment.SourceHLTV:     {second.ID: {TeamID: second.ID, GlobalRank: &hltvRank, PublishedAt: time.Date(2026, 8, 28, 10, 0, 0, 0, time.UTC)}},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if !strings.Contains(sent.description, "VRS 30.08") || !strings.Contains(sent.description, "HLTV 28.08") {
		t.Fatalf("expected each source named next to its own date, got %q", sent.description)
	}
}

func TestSend_MissingHLTVOmitsTheLineCleanly(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	if strings.Contains(sent.description, "HLTV") || strings.Contains(sent.description, "🌐") {
		t.Fatalf("expected no HLTV line when rankings aren't wired, got %q", sent.description)
	}
}

func TestSend_DescriptionHasNoLeadingOrTrailingBlankLines(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	if strings.HasPrefix(sent.description, "\n") || strings.HasSuffix(sent.description, "\n") {
		t.Fatalf("expected no leading/trailing blank line, got %q", sent.description)
	}
}

func TestSend_DescriptionHasNoExtraBlankLinesBetweenBlocks(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	firstRank, secondRank := 1, 3
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if strings.Contains(sent.description, "\n\n") {
		t.Fatalf("expected no blank line between description blocks, got %q", sent.description)
	}
}

// The old " • " separator that used to squeeze every insight into one
// crowded question line must never appear anywhere in the new payload.
func TestSend_NoLongerUsesTheOldBulletSeparator(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	catalog := &factsCatalog{dataCatalog: &dataCatalog{}, facts: competition.MatchFacts{
		FirstEventBalance:  competition.TeamBalance{Wins: 2, Losses: 1},
		SecondEventBalance: competition.TeamBalance{Wins: 1, Losses: 1},
	}}
	firstRank, secondRank := 1, 3
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}
	sent := sendTestPoll(t, catalog, PollEnrichmentSources{Rankings: rankings}, first, second)
	if strings.Contains(sent.question, " • ") || strings.Contains(sent.description, " • ") {
		t.Fatalf("expected the old bullet separator to be gone entirely, got question=%q description=%q", sent.question, sent.description)
	}
}

func TestSend_OmitsVRSLineWhenLookupFails(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	rankings := &fakeRankingRepository{err: errors.New("ranking cache unavailable")}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{Rankings: rankings}, first, second)
	if strings.Contains(sent.description, "VRS") {
		t.Fatalf("expected no VRS line when the cache lookup errors, got %q", sent.description)
	}
}

func TestSend_IncludesLocalFormAndH2H(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	catalog := &factsCatalog{dataCatalog: &dataCatalog{}, facts: competition.MatchFacts{
		FirstForm:  competition.TeamBalance{Wins: 4, Losses: 1},
		SecondForm: competition.TeamBalance{Wins: 3, Losses: 2},
		HeadToHead: competition.TeamBalance{Wins: 6, Losses: 4},
	}}
	sent := sendTestPoll(t, catalog, PollEnrichmentSources{}, first, second)
	if !strings.Contains(sent.description, "4–1 · 3–2") {
		t.Fatalf("expected the form line in description, got %q", sent.description)
	}
	if !strings.Contains(sent.description, "6–4") {
		t.Fatalf("expected the H2H line in description, got %q", sent.description)
	}
}

// --- close_date ---

func TestSend_SetsCloseDateForANormalLeadTime(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPoll(t, nil, PollEnrichmentSources{}, first, second)
	if sent.closeDate == nil {
		t.Fatal("expected close_date to be set for a poll closing an hour from now")
	}
}

func TestSend_OmitsCloseDateForManagedPoll(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "Spirit"}
	second := competition.Team{ID: common.NewTeamID(), Name: "NAVI"}
	sent := sendTestPollForGame(t, nil, PollEnrichmentSources{}, first, second, competition.GameCS2, true)
	if sent.closeDate != nil || !strings.Contains(sent.description, "на момент публикации") {
		t.Fatalf("managed poll rendered as a fixed deadline: %+v", sent)
	}
}

// TestSend_OmitsCloseDateWhenTheLeadTimeIsTooShort covers a match starting
// almost immediately: sendPoll would reject close_date outright below its
// documented 5-second minimum, so Send must skip the field entirely rather
// than risk the whole call failing over it — the scheduled CloseDue job
// still closes the poll the ordinary way.
func TestSend_OmitsCloseDateWhenTheLeadTimeIsTooShort(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	client := NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	chats := newFakeChats()
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	eventID := common.NewEventID()
	format, err := competition.NewSeriesFormat(competition.BestOf, 3)
	if err != nil {
		t.Fatal(err)
	}
	scheduledAt := time.Now().Add(2 * time.Second)
	matchID := common.NewMatchID()
	match := competition.Match{
		ID: matchID, EventID: eventID, Format: format, Status: competition.MatchNotStarted,
		FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "Spirit"},
		SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "NAVI"},
		ScheduledAt: &scheduledAt,
	}
	catalog := &dataCatalog{
		events:           map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: competition.GameCS2}},
		unstartedMatches: map[common.EventID][]competition.Match{eventID: {match}},
	}
	score, err := competition.NewMatchScore(2, 0)
	if err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: matchID,
		Options: []prediction.Option{{Index: 0, Score: score}},
		Status:  prediction.PollOpen, ClosesAt: scheduledAt,
	}
	gateway := NewPollGateway(client, catalog, chats, texts, slog.Default(), PollEnrichmentSources{})
	if _, err := gateway.Send(context.Background(), poll); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if c["__method"] == "sendPoll" {
			if _, ok := c["close_date"]; ok {
				t.Fatalf("expected no close_date for a 2-second lead time, got %v", c["close_date"])
			}
			return
		}
	}
	t.Fatal("no sendPoll call recorded")
}

// TestStop_TreatsAlreadyClosedAsSuccess covers the race close_date
// introduces: the scheduled CloseDue job's own stopPoll call can lose the
// race to Telegram's own timer and arrive after the poll is already closed
// — that must not surface as an error.
func TestStop_TreatsAlreadyClosedAsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: poll has already been closed"}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	gateway := NewPollGateway(client, &dataCatalog{}, newFakeChats(), texts, slog.Default(), PollEnrichmentSources{})
	messageID := int64(42)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -1}, TelegramMessageID: &messageID}
	if err := gateway.Close(context.Background(), poll); err != nil {
		t.Fatalf("expected 'poll has already been closed' to be treated as success, got %v", err)
	}
}

// TestStop_TreatsCantBeStoppedAsSuccess is a regression test for a real
// production incident: Telegram uses "poll can't be stopped" for the exact
// same already-closed condition "poll has already been closed" covers, and
// the un-caught wording left CloseDue retrying the same handful of stuck
// polls on every tick, indefinitely, since a stop() that returned an
// error never let close() persist the local CLOSED status.
func TestStop_TreatsCantBeStoppedAsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: poll can't be stopped"}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	gateway := NewPollGateway(client, &dataCatalog{}, newFakeChats(), texts, slog.Default(), PollEnrichmentSources{})
	messageID := int64(42)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -1}, TelegramMessageID: &messageID}
	if err := gateway.Close(context.Background(), poll); err != nil {
		t.Fatalf("expected 'poll can't be stopped' to be treated as success, got %v", err)
	}
}

func TestStop_PropagatesOtherErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: not enough rights to manage polls"}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	gateway := NewPollGateway(client, &dataCatalog{}, newFakeChats(), texts, slog.Default(), PollEnrichmentSources{})
	messageID := int64(42)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -1}, TelegramMessageID: &messageID}
	if err := gateway.Close(context.Background(), poll); err == nil {
		t.Fatal("expected an unrelated stopPoll error to propagate")
	}
}

// A chat that follows two games gets the game named on the poll's
// tournament line — a match between two team names says nothing about
// which game it is. One game followed means no marker: the poll is dense
// enough without repeating what everyone already knows.
func TestSend_NamesTheGameOnlyWhenTheChatFollowsMoreThanOne(t *testing.T) {
	send := func(t *testing.T, games []competition.GameCode) string {
		t.Helper()
		srv, calls := newRecordingServer(t)
		defer srv.Close()
		client := NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())
		texts, err := LoadTexts()
		if err != nil {
			t.Fatal(err)
		}
		chats := newFakeChats()
		chatID := common.ChatID{Value: -1}
		if _, err := chats.Save(context.Background(), chat.Settings{
			ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := chats.SetEnabledGames(context.Background(), chatID, games); err != nil {
			t.Fatal(err)
		}

		eventID, matchID := common.NewEventID(), common.NewMatchID()
		format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
		scheduledAt := time.Now().Add(time.Hour)
		match := competition.Match{
			ID: matchID, EventID: eventID, Format: format, Status: competition.MatchNotStarted,
			FirstTeam: &competition.Team{Name: "Spirit"}, SecondTeam: &competition.Team{Name: "Falcons"},
			ScheduledAt: &scheduledAt,
		}
		catalog := &dataCatalog{
			events:           map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: competition.GameCS2}},
			unstartedMatches: map[common.EventID][]competition.Match{eventID: {match}},
		}
		score, _ := competition.NewMatchScore(2, 0)
		poll := prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: matchID,
			Options: []prediction.Option{{Index: 0, Score: score}},
			Status:  prediction.PollOpen, ClosesAt: scheduledAt,
		}
		gateway := NewPollGateway(client, catalog, chats, texts, slog.Default(), PollEnrichmentSources{})
		if _, err := gateway.Send(context.Background(), poll); err != nil {
			t.Fatal(err)
		}
		for _, c := range *calls {
			if c["__method"] == "sendPoll" {
				d, _ := c["description"].(string)
				return d
			}
		}
		t.Fatal("no sendPoll call recorded")
		return ""
	}

	both := send(t, []competition.GameCode{competition.GameCS2, competition.GameDota2})
	if !strings.Contains(both, ru(t, "game.cs2_short")) {
		t.Fatalf("expected the game named for a two-game chat:\n%s", both)
	}
	// It rides on the tournament line rather than adding one of its own.
	for _, line := range strings.Split(both, "\n") {
		if strings.Contains(line, ru(t, "game.cs2_short")) && !strings.Contains(line, "Major") {
			t.Fatalf("the game must share the tournament line, got %q", line)
		}
	}

	single := send(t, []competition.GameCode{competition.GameCS2})
	if strings.Contains(single, ru(t, "game.cs2_short")) {
		t.Fatalf("a single-game chat needs no game marker:\n%s", single)
	}
}

// The flag rides in the poll's question, next to the team it belongs to —
// the only place a "team badge" fits: the question is plain text and the
// description is HTML without image support.
func TestSend_QuestionCarriesTheTeamsCountryFlags(t *testing.T) {
	poll := sendTestPoll(t, nil, PollEnrichmentSources{},
		competition.Team{ID: common.NewTeamID(), Name: "Spirit", Location: "RU"},
		competition.Team{ID: common.NewTeamID(), Name: "Falcons"}) // country unknown

	if !strings.Contains(poll.question, "🇷🇺 Spirit") {
		t.Fatalf("expected the flag next to the team it belongs to, got %q", poll.question)
	}
	if strings.Contains(poll.question, " Falcons") && strings.Contains(poll.question, "🏳") {
		t.Fatalf("an unknown country must not become a placeholder flag: %q", poll.question)
	}
	if !strings.Contains(poll.question, "Falcons") {
		t.Fatalf("the second team must still be named: %q", poll.question)
	}
}

// The same guard on the way out. A ranking row written before the sync
// learned to scope itself is still in the database; a Dota 2 poll must not
// show it, however it got there.
func TestSend_NeverShowsACounterStrikeRankingInAnotherGamesPoll(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "BetBoom Team"}
	second := competition.Team{ID: common.NewTeamID(), Name: "Team Spirit"}
	firstRank, secondRank := 1, 3
	rankings := &fakeRankingRepository{rankings: map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {TeamID: first.ID, GlobalRank: &firstRank},
		second.ID: {TeamID: second.ID, GlobalRank: &secondRank},
	}}

	dota := &dataCatalog{}
	sent := sendTestPollForGame(t, dota, PollEnrichmentSources{Rankings: rankings}, first, second, competition.GameDota2)

	if strings.Contains(sent.description, "VRS") || strings.Contains(sent.description, "#1") {
		t.Fatalf("a Dota 2 poll must carry no Counter-Strike ranking, got %q", sent.description)
	}
	// The rest of the poll is unaffected: this removes a wrong line, it
	// doesn't blank the description.
	if !strings.Contains(sent.description, "🏆 Major") {
		t.Fatalf("expected the tournament line to survive, got %q", sent.description)
	}
}

func TestStopFinalizesPermanentlyUnavailablePoll(t *testing.T) {
	for _, tc := range []struct {
		name, description string
		code              int
	}{
		{"removed", "Forbidden: bot was kicked from the group chat", 403},
		{"deleted chat", "Bad Request: chat not found", 400},
		{"deleted message", "Bad Request: message to edit not found", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": tc.code, "description": tc.description})
			}))
			defer server.Close()
			gateway := NewPollGateway(NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client()), &dataCatalog{}, newFakeChats(), nil, slog.Default(), PollEnrichmentSources{})
			messageID := int64(42)
			if err := gateway.stop(context.Background(), prediction.Poll{ChatID: common.ChatID{Value: -1}, TelegramMessageID: &messageID}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPollOptionIDsBindByUniqueLabel(t *testing.T) {
	request := []map[string]string{{"text": "2:0 (1.45)"}, {"text": "0:2 (2.31)"}}
	var response ElectionPoll
	if err := json.Unmarshal([]byte(`{"options":[{"text":"0:2 (2.31)","persistent_id":"b"},{"text":"2:0 (1.45)","persistent_id":"a"}]}`), &response); err != nil {
		t.Fatal(err)
	}
	if got := pollOptionIDs(request, response.Options); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatal("reordered options were not mapped back to original scores")
	}
	first, second := response.Options[1], response.Options[0]
	for _, sent := range [][]ElectionOption{
		nil, {first}, {first, first}, {first, {Text: second.Text, PersistentID: first.PersistentID}},
		{first, {Text: first.Text, PersistentID: second.PersistentID}},
		{first, {Text: second.Text}}, {first, {Text: "0:2", PersistentID: second.PersistentID}},
	} {
		if got := pollOptionIDs(request, sent); got != nil {
			t.Fatal("accepted ambiguous or incomplete option mapping")
		}
	}
}

func TestStopMissingMessage(t *testing.T) {
	for _, tc := range []struct {
		code        int
		description string
		gone        bool
	}{
		{400, "message with poll to stop not found", true},
		{400, "message poll not found", false},
		{500, "message with poll to stop not found", false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.code)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": tc.code, "description": "Bad Request: " + tc.description})
		}))
		client := NewClient(Config{BaseURL: server.URL, Token: "fixture"}, server.Client())
		g := &PollGateway{client: client}
		id := int64(42)
		err := g.Close(t.Context(), prediction.Poll{ChatID: common.ChatID{Value: -1}, TelegramMessageID: &id})
		server.Close()
		if err == nil || errors.Is(err, prediction.ErrPollMessageGone) != tc.gone {
			t.Errorf("unexpected stop classification for %d %s", tc.code, tc.description)
		}
	}
}

func TestOpenDotaSnapshotDates(t *testing.T) {
	first := competition.Team{ID: common.NewTeamID(), Name: "A"}
	second := competition.Team{ID: common.NewTeamID(), Name: "B"}
	now := time.Date(2026, 8, 30, 10, 0, 0, 0, time.UTC)
	rank := 2
	rows := map[common.TeamID]enrichment.TeamRanking{
		first.ID:  {Source: enrichment.SourceOpenDota, GlobalRank: &rank, PublishedAt: now},
		second.ID: {Source: enrichment.SourceOpenDota, GlobalRank: &rank, PublishedAt: now.Add(-24 * time.Hour)},
	}
	repo := &fakeRankingRepository{bySource: map[enrichment.Source]map[common.TeamID]enrichment.TeamRanking{enrichment.SourceOpenDota: rows}}
	sent := sendTestPollForGame(t, &dataCatalog{}, PollEnrichmentSources{Rankings: repo}, first, second, competition.GameDota2)
	if !strings.Contains(sent.description, "Данные получены: 30.08 / 29.08") || strings.Contains(sent.description, "Обновлено:") {
		t.Error("missing or misleading OpenDota retrieval dates")
	}
	rows[first.ID] = enrichment.TeamRanking{GlobalRank: &rank}
	if got := rankingUpdatedLabel(rows, first.ID, second.ID, time.FixedZone("local", -11*3600)); got != "— / 28.08" {
		t.Errorf("unknown date and timezone: %q", got)
	}
	rows[second.ID] = enrichment.TeamRanking{PublishedAt: now}
	if got := rankingUpdatedLabel(rows, first.ID, second.ID, time.UTC); got != "" {
		t.Errorf("date without visible value: %q", got)
	}
}
