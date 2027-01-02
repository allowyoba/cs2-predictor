package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"strings"
	"testing"
)

type scopedPointsChats struct {
	chat.Repository
	mode   competition.PointsMode
	writes int
}

func (r *scopedPointsChats) PointsOverrides(context.Context, common.ChatID, common.EventID) (map[competition.GameCode]competition.PointsMode, competition.PointsMode, error) {
	return map[competition.GameCode]competition.PointsMode{competition.GameCS2: r.mode}, "", nil
}
func (r *scopedPointsChats) SetPointsOverride(_ context.Context, _ common.ChatID, _ competition.GameCode, _ common.EventID, m competition.PointsMode) (bool, error) {
	r.writes++
	changed := r.mode != m
	r.mode = m
	return changed, nil
}
func TestScopedPoints(t *testing.T) {
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		h, _, s, calls := setupHistoryTest(t)
		repo := &scopedPointsChats{Repository: h.Chats}
		h.Chats = repo
		s.Locale = locale
		s.EnabledGames = []competition.GameCode{competition.GameCS2}
		s.PointsMode = competition.PointsCurrent
		for _, action := range []string{"series", "reset"} {
			data := "cfg:pts:CS2:" + action
			if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(allButtonLabels(*calls)[data], "✓") {
				t.Fatal("missing selected scale", action)
			}
		}
		for _, data := range []string{"cfg:pts:DOTA2:series", "cfg:pts:CS2:invalid", "cfg:pts:bad.0:reset"} {
			if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err == nil {
				t.Fatal("accepted invalid scope")
			}
		}
		data := "cfg:pts:CS2:exact"
		cb := dmCallback(data)
		cb.From.ID = 2
		for _, id := range []int64{1, 2} {
			cb.Message.Chat.ID = id
			_, _ = h.routeCallback(t.Context(), cb, s, data)
		}
		if repo.writes != 2 || repo.mode != "" {
			t.Fatal("unexpected override")
		}
	}
}
func TestScopedPointsButtonBudget(t *testing.T) {
	prefix := chatScope(common.ChatID{Value: -4503599627370495}).prefix()
	for _, m := range scoringModes {
		if len(prefix+eventPointsRoute(common.NewEventID(), 2147483647)+":"+string(m)) > 64 {
			t.Fatal("callback too long")
		}
	}
}
