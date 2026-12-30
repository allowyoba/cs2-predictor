package pandascore

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestArchivedPlayoffsChecksScopeAndRegularQuota(t *testing.T) {
	const match = `{"id":11,"name":"Semifinal 2: A vs B","tournament":{"id":21,"name":"Playoffs"},"serie":{"id":31}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/csgo/matches" || q.Get("filter[videogame_title]") != "cs-2" || q.Get("page") != "1" {
			t.Error("wrong archive path")
		}
		switch q.Get("filter[id]") {
		case "11,12":
			_, _ = fmt.Fprint(w, "["+match+`,{"id":12,"name":"Final: A vs B","tournament":{"id":22,"name":"Groups"},"serie":{"id":31}}]`)
		case "13":
			_, _ = fmt.Fprint(w, "["+match+"]")
		case "11":
			_, _ = fmt.Fprint(w, "["+match+","+match+"]")
		default:
			t.Error("invalid request sent")
		}
	}))
	defer srv.Close()
	cfg := DefaultConfig()
	cfg.Token = "test"
	cfg.BaseURL = srv.URL
	src := NewProvider(cfg, srv.Client())
	budget := &testRequestBudget{deadlineCheck: true}
	src.Budget = budget
	const game = competition.GameCS2
	refs, err := src.ArchivedPlayoffs(t.Context(), game, []string{"11", "12"})
	if err != nil || len(refs) != 1 || refs[0].Round.Code != "semifinal" || refs[0].Round.Slot != 2 || refs[0].Stage != "21" || refs[0].Event != "31" || budget.deadlineCheck || budget.token == "" {
		t.Fatal("missing verified round or regular request")
	}
	for _, ids := range [][]string{{"13"}, {"11"}, {"11", "11"}, {"bad"}, {"12&extra=1"}, nil} {
		if _, err := src.ArchivedPlayoffs(t.Context(), game, ids); err == nil {
			t.Fatal("unexpected response accepted")
		}
	}
}
