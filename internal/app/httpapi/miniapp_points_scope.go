package httpapi

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type pointsScopeStore interface {
	PointsScopes(context.Context, common.ChatID) ([]chat.PointsScope, error)
	SetPointsOverride(context.Context, common.ChatID, competition.GameCode, common.EventID, competition.PointsMode) (bool, error)
}

type pointsScopeDTO struct {
	Game  competition.GameCode   `json:"game"`
	Event string                 `json:"event,omitempty"`
	Name  string                 `json:"name,omitempty"`
	Mode  competition.PointsMode `json:"mode"`
}

func managedSettingsView(ctx context.Context, store MiniAppSettings, switches common.NotifySwitchboard, s chat.Settings) (chatSettingsDTO, error) {
	view, err := chatSettingsView(ctx, switches, s)
	repo, ok := store.(pointsScopeStore)
	if err != nil || !ok {
		return view, err
	}
	scopes, err := repo.PointsScopes(ctx, s.ChatID)
	if err != nil {
		return view, err
	}
	for _, scope := range scopes {
		item := pointsScopeDTO{Game: scope.Game, Name: scope.EventName, Mode: scope.Mode}
		if scope.EventID != (common.EventID{}) {
			item.Event = scope.EventID.Value.String()
		}
		view.PointsScopes = append(view.PointsScopes, item)
	}
	return view, nil
}

func applyPointsScope(ctx context.Context, store MiniAppSettings, id common.ChatID, p pointsScopeDTO) error {
	repo, ok := store.(pointsScopeStore)
	if !ok || (!p.Mode.Valid() && p.Mode != "inherit") {
		return errInvalidSetting
	}
	if p.Mode == "inherit" {
		p.Mode = ""
	}
	scopes, err := repo.PointsScopes(ctx, id)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		event := ""
		if scope.EventID != (common.EventID{}) {
			event = scope.EventID.Value.String()
		}
		if scope.Game != p.Game || event != p.Event {
			continue
		}
		if scope.Mode == p.Mode {
			return nil
		}
		changed, err := repo.SetPointsOverride(ctx, id, p.Game, scope.EventID, p.Mode)
		if err != nil {
			return err
		}
		if !changed {
			return errInvalidSetting
		}
		return nil
	}
	return errInvalidSetting
}
