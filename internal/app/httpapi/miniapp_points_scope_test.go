package httpapi

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"testing"
)

type testScopeSettings struct {
	*stubSettings
	scope  chat.PointsScope
	writes int
}

func (s *testScopeSettings) PointsScopes(context.Context, common.ChatID) ([]chat.PointsScope, error) {
	return []chat.PointsScope{s.scope}, nil
}

func (s *testScopeSettings) SetPointsOverride(_ context.Context, id common.ChatID, g competition.GameCode, e common.EventID, m competition.PointsMode) (bool, error) {
	s.writes++
	if id.Value != -10 || s.scope.Game != g || s.scope.EventID != e {
		return false, nil
	}
	s.scope.Mode = m
	return true, nil
}

func TestMiniAppPointsScope(t *testing.T) {
	id := common.ChatID{Value: -10}
	store := &testScopeSettings{stubSettings: newStubSettings(), scope: chat.PointsScope{Game: competition.GameDota2, EventID: common.NewEventID(), EventName: "Cup"}}
	store.settings[id.Value] = chat.Settings{ChatID: id, Active: true, PointsMode: competition.PointsCurrent}
	patch := func(p chatPatch) (chatSettingsDTO, error) {
		return updateManagedChatSettings(t.Context(), store, nil, id, p)
	}
	event := store.scope.EventID.Value.String()
	dto := pointsScopeDTO{Game: competition.GameDota2, Event: event, Mode: competition.PointsSeries}
	for _, bad := range []chatPatch{
		{PointsScope: &dto, PointsMode: &dto.Mode},
		{PointsScope: &pointsScopeDTO{Game: competition.GameCS2, Event: event, Mode: "series"}},
		{PointsScope: &pointsScopeDTO{Game: dto.Game, Event: "old", Mode: "series"}},
		{PointsScope: &pointsScopeDTO{Game: dto.Game, Event: event}},
	} {
		if _, err := patch(bad); !errors.Is(err, errInvalidSetting) {
			t.Fatal("accepted invalid override", err)
		}
	}
	if store.writes != 0 {
		t.Fatal("invalid settings changed group")
	}
	for _, m := range []competition.PointsMode{"series", "series", "inherit"} {
		dto.Mode = m
		view, err := patch(chatPatch{PointsScope: &dto})
		want := m
		if m == "inherit" {
			want = ""
		}
		if err != nil || len(view.PointsScopes) != 1 || view.PointsScopes[0].Event != event || view.PointsScopes[0].Mode != want || view.PointsMode != competition.PointsCurrent {
			t.Fatal("incorrect readback", err)
		}
	}
	if store.writes != 2 {
		t.Fatal("repeated write")
	}
}
