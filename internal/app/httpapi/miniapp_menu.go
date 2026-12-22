package httpapi

import (
	"cs2predictor/internal/domain/chat"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"cs2predictor/internal/platform/common"
)

func menuHandler(deps MiniAppDeps, menu common.MenuSurface) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if menu == nil {
			http.Error(w, "menu unavailable", http.StatusServiceUnavailable)
			return
		}
		var action common.MenuAction
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&action); err != nil || len(action.Callback) > 128 || utf8.RuneCountInString(action.Text) > 4000 || len(action.Prompt) > 8192 || (action.Callback != "" && action.Text != "") || (action.TopicID != nil && (action.Callback != "" || action.Text != "")) {
			http.Error(w, "invalid action", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "invalid action", http.StatusBadRequest)
			return
		}
		action.ActorName = strings.TrimSpace(user.Profile.FirstName + " " + user.Profile.LastName)
		if user.Profile.Username != "" {
			name := user.Profile.Username
			action.ActorUsername = &name
		}
		body, err := menu.Menu(r.Context(), user.ID, user.Locale, action)
		if err != nil {
			if errors.Is(err, chat.ErrAccessDenied) {
				http.Error(w, "access denied", http.StatusForbidden)
				return
			}
			miniAppError(w, deps.Log, "menu unavailable", err)
			return
		}
		writeJSON(w, body)
	})
}

// adminMenuHandler serves the administration landing without running a user action.
func adminMenuHandler(deps MiniAppDeps, menu common.MenuSurface) http.Handler {
	return menuLanding(deps, menu, "hub:admin")
}

// Fixed read-only entry points are safe to refresh when Telegram resumes.
func menuLanding(deps MiniAppDeps, menu common.MenuSurface, entry string) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if menu == nil {
			http.Error(w, "menu unavailable", http.StatusServiceUnavailable)
			return
		}
		action := common.MenuAction{Callback: entry}
		if entry != "hub:admin" {
			selected, err := scopeFrom(r)
			if err != nil || (selected.ChatID != nil && selected.ChatID.Value >= 0) {
				http.Error(w, "invalid group", http.StatusBadRequest)
				return
			}
			if selected.ChatID != nil {
				action.Callback += ":" + strconv.FormatInt(selected.ChatID.Value, 36) + ":0"
			}
		}
		view, err := menu.Menu(r.Context(), user.ID, user.Locale, action)
		if errors.Is(err, chat.ErrAccessDenied) {
			writeJSON(w, common.MenuView{Messages: []json.RawMessage{}})
			return
		}
		if err != nil {
			miniAppError(w, deps.Log, "menu unavailable", err)
			return
		}
		writeJSON(w, view)
	})
}
