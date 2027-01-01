package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

type fakeSyncStateRepo struct {
	states map[enrichment.Source]*enrichment.SyncState
	err    error
	calls  int
}

func (f *fakeSyncStateRepo) States(_ context.Context, sources []enrichment.Source) (map[enrichment.Source]*enrichment.SyncState, error) {
	f.calls++
	states := map[enrichment.Source]*enrichment.SyncState{}
	for _, source := range sources {
		states[source] = f.states[source]
		if states[source] == nil {
			states[source] = &enrichment.SyncState{Provider: source}
		}
	}
	return states, f.err
}

func providerStatusMsg(userID int64) *Message {
	text := "/provider_status"
	return &Message{Chat: Chat{ID: userID, Type: "private"}, From: &User{ID: userID}, Text: &text}
}

func TestProviderStatus_DeniedForNonRootOperator(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)
	handler.TeamMatchOperatorChatIDs = []int64{1}
	handler.ProviderHealth = func(context.Context) (app.HealthStatus, map[string]any, error) {
		t.Fatal("unauthorized provider read")
		return "", nil, nil
	}
	states := &fakeSyncStateRepo{}
	handler.EnrichmentState = states
	handler.EnrichmentSources = []enrichment.Source{enrichment.SourceValveVRS}

	if err := handler.handlePrivateMessage(context.Background(), providerStatusMsg(2)); err != nil {
		t.Fatal(err)
	}
	if states.calls != 0 || !strings.Contains(findSendMessageText(t, *calls), ru(t, "error.forbidden")) {
		t.Fatalf("expected forbidden reply for a non-root user, got %q", findSendMessageText(t, *calls))
	}
}

func TestProviderStatus_RootOperatorSeesNeverSyncedProvider(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)
	handler.TeamMatchOperatorChatIDs = []int64{1}
	handler.EnrichmentState = &fakeSyncStateRepo{}
	handler.EnrichmentSources = []enrichment.Source{enrichment.SourceHLTV}

	if err := handler.handlePrivateMessage(context.Background(), providerStatusMsg(1)); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, string(enrichment.SourceHLTV)) {
		t.Fatalf("expected the HLTV source named, got %q", body)
	}
	if !strings.Contains(body, ru(t, "providers.never")) {
		t.Fatalf("expected a never-synced provider to say so, got %q", body)
	}
	if !strings.Contains(body, "⚪") {
		t.Fatalf("expected the unknown-status icon for a never-synced provider, got %q", body)
	}
}

func TestProviderStatus_ShowsFailureDetails(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)
	handler.TeamMatchOperatorChatIDs = []int64{1}
	lastError := time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)
	handler.EnrichmentState = &fakeSyncStateRepo{states: map[enrichment.Source]*enrichment.SyncState{
		enrichment.SourceHLTV: {Provider: enrichment.SourceHLTV, LastErrorAt: &lastError, LastError: "apify: HTTP 401 private response", ConsecutiveFailures: 3},
	}}
	handler.EnrichmentSources = []enrichment.Source{enrichment.SourceHLTV}

	if err := handler.handlePrivateMessage(context.Background(), providerStatusMsg(1)); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, "🔴") {
		t.Fatalf("expected the down-status icon for a failing provider, got %q", body)
	}
	if !strings.Contains(body, "http_401") || strings.Contains(body, "private response") {
		t.Fatal("missing error category or leaked provider response")
	}
	if !strings.Contains(body, "3") {
		t.Fatalf("expected the consecutive-failure count, got %q", body)
	}
}

func TestProviderStatus_StateLookupErrorIsSurfacedNotSwallowed(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)
	handler.TeamMatchOperatorChatIDs = []int64{1}
	handler.EnrichmentState = &fakeSyncStateRepo{err: context.DeadlineExceeded}
	handler.EnrichmentSources = []enrichment.Source{enrichment.SourceHLTV}

	if err := handler.handlePrivateMessage(context.Background(), providerStatusMsg(1)); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, ru(t, "providers.status_error")) {
		t.Fatalf("expected the status-error text for a failed lookup, got %q", body)
	}
}

func TestProviderStatus_EmptyWhenNothingConfigured(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)
	handler.TeamMatchOperatorChatIDs = []int64{1}

	if err := handler.handlePrivateMessage(context.Background(), providerStatusMsg(1)); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, ru(t, "providers.empty")) {
		t.Fatalf("expected the empty-state text when no gateway/sources are wired, got %q", body)
	}
}

// --- formatting units (no gateway construction needed) ---

func TestFormatCompetitionProviderStatus_RendersStatusAndDetails(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 1, 3, 0, 0, 0, time.UTC)
	got := formatCompetitionProviderStatus(texts, common.LocaleRU, app.HealthDown,
		map[string]any{"lastSuccess": "2026-09-01T00:00:00Z"}, now)
	if !strings.Contains(got, "PandaScore") {
		t.Fatalf("expected the provider name, got %q", got)
	}
	if !strings.Contains(got, "🔴") {
		t.Fatalf("expected the down icon, got %q", got)
	}
	// Three hours before "now", said as an age rather than as a timestamp
	// somebody has to subtract in their head.
	if !strings.Contains(got, ru(t, "providers.hours", 3)) {
		t.Fatalf("expected the age of the last success, got %q", got)
	}
}

// A feed's freshness only means something against how often it is supposed
// to run: three hours is an outage for a fifteen-minute poll and normal for
// a weekly fetch. The screen has to say which it is.
func TestProviderStatus_JudgesFreshnessAgainstTheConfiguredInterval(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	now := handler.Clock.Now()
	threeHoursAgo := now.Add(-3 * time.Hour)
	st := &enrichment.SyncState{Provider: enrichment.Source("TEST_FORM"), LastSuccessAt: &threeHoursAgo}

	handler.EnrichmentIntervals = map[enrichment.Source]time.Duration{enrichment.Source("TEST_FORM"): 15 * time.Minute}
	overdue := handler.enrichmentRow(common.LocaleRU, enrichment.Source("TEST_FORM"), st)
	if overdue.severity != severityDown {
		t.Fatalf("a feed three hours late on a fifteen-minute schedule reads as healthy: %q", overdue.text)
	}
	if !strings.Contains(overdue.text, ru(t, "providers.overdue", humanAge(handler.Texts, common.LocaleRU, 165*time.Minute))) {
		t.Fatalf("expected the screen to say how overdue it is, got %q", overdue.text)
	}

	handler.EnrichmentIntervals = map[enrichment.Source]time.Duration{enrichment.Source("TEST_FORM"): 7 * 24 * time.Hour}
	fine := handler.enrichmentRow(common.LocaleRU, enrichment.Source("TEST_FORM"), st)
	if fine.severity != severityOK {
		t.Fatalf("the same timestamp on a weekly schedule must be fine: %q", fine.text)
	}

	// The source is named the way somebody says it, not the way the
	// database spells it.
	if strings.Contains(fine.text, string(enrichment.Source("TEST_FORM"))) && providerName(enrichment.SourceValveVRS) != "Valve VRS" {
		t.Fatalf("provider names are still raw constants: %q", fine.text)
	}
}

// An error the source has already recovered from must not be presented as
// the current state of affairs. A two-week-old Apify timeout sitting under a
// healthy HLTV, labelled exactly like a live fault, is what made a working
// provider look broken.
func TestProviderStatus_MarksAnErrorTheSourceRecoveredFromAsPast(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	now := handler.Clock.Now()
	handler.EnrichmentIntervals = map[enrichment.Source]time.Duration{enrichment.SourceHLTV: 7 * 24 * time.Hour}

	failedLongAgo := now.Add(-13 * 24 * time.Hour)
	succeededSince := now.Add(-24 * time.Hour)
	recovered := handler.enrichmentRow(common.LocaleRU, enrichment.SourceHLTV, &enrichment.SyncState{
		Provider: enrichment.SourceHLTV, LastSuccessAt: &succeededSince, LastErrorAt: &failedLongAgo,
		LastError: "apify hltv ranking request failed",
	})
	if recovered.severity != severityOK {
		t.Fatalf("a weekly source that succeeded yesterday is healthy: %q", recovered.text)
	}
	if !strings.Contains(recovered.text, ru(t, "providers.last_error_resolved")) {
		t.Fatalf("expected the old error labelled as resolved, got %q", recovered.text)
	}
	// The stored failure may predate category-only writes.
	if strings.Contains(recovered.text, "apify hltv ranking request failed") || !strings.Contains(recovered.text, "other") {
		t.Fatal("legacy failure was not categorized")
	}

	// A source still failing says so plainly, with no softening label.
	failing := handler.enrichmentRow(common.LocaleRU, enrichment.SourceHLTV, &enrichment.SyncState{
		Provider: enrichment.SourceHLTV, LastSuccessAt: &failedLongAgo, LastErrorAt: &succeededSince,
		LastError: "apify hltv ranking request failed", ConsecutiveFailures: 3,
	})
	if failing.severity != severityDown {
		t.Fatalf("a source with failures piling up is down: %q", failing.text)
	}
	if strings.Contains(failing.text, ru(t, "providers.last_error_resolved")) {
		t.Fatalf("a live failure must not be labelled resolved: %q", failing.text)
	}
}

func TestProviderStatusBatchedAcrossGames(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	states := &fakeSyncStateRepo{}
	h.EnrichmentState = states
	h.EnrichmentSources = []enrichment.Source{enrichment.SourceHLTV, enrichment.SourceValveVRS, enrichment.SourceOpenDota}
	h.ProviderHealth = func(context.Context) (app.HealthStatus, map[string]any, error) {
		return app.HealthUnknown, nil, context.DeadlineExceeded
	}
	for i, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		rows := h.collectProviderRows(t.Context(), locale)
		if len(rows) != 4 || states.calls != i+1 {
			t.Fatal("expected a single ranking query and all sources")
		}
		if !strings.Contains(rows[0].text, "PandaScore") || !strings.Contains(rows[0].text, h.Texts.Get("providers.status_error", locale)) || strings.Contains(rows[0].text, "deadline") {
			t.Fatal("missing or unsafe error")
		}
		if !strings.Contains(rows[3].text, "OpenDota") || rows[3].severity != severityUnknown {
			t.Fatal("missing Dota status")
		}
	}
}
