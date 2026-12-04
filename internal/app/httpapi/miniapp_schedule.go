package httpapi

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type personalScheduleReader interface {
	SubscriptionSchedule(context.Context, common.ChatID, competition.GameCode, time.Time, int, bool) ([]scoring.ScheduledPrediction, error)
}

const (
	schedulePreviewLimit = 100
	scheduleExportLimit  = 1000
)

type scheduleEntryDTO struct {
	Game     string    `json:"game"`
	Event    string    `json:"event"`
	First    string    `json:"first_team"`
	Second   string    `json:"second_team"`
	StartsAt time.Time `json:"starts_at"`
	Status   string    `json:"status"`
	PollURL  string    `json:"poll_url,omitempty"`
}

type scheduleDTO struct {
	Entries   []scheduleEntryDTO `json:"entries"`
	Truncated bool               `json:"truncated"`
}

type scheduleMembership interface {
	IsMember(context.Context, common.ChatID, common.UserID) (bool, error)
}

func scheduleHandler(deps MiniAppDeps, authz MiniAppAuthorizer) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		reader, ok := deps.Stats.(personalScheduleReader)
		if !ok {
			http.Error(w, "schedule unavailable", http.StatusServiceUnavailable)
			return
		}
		if format := r.PathValue("format"); format != "" && format != "ics" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		chatID, err := scheduleChat(r.Context(), user.ID, selected.ChatID, authz)
		if err != nil {
			miniAppError(w, deps.Log, "membership check unavailable", err)
			return
		}
		if chatID == nil {
			http.Error(w, "schedule access denied", http.StatusForbidden)
			return
		}
		now := deps.Clock.Now()
		export := r.PathValue("format") == "ics"
		limit := schedulePreviewLimit
		if export {
			limit = scheduleExportLimit
		}
		items, err := reader.SubscriptionSchedule(r.Context(), *chatID, selected.Game, now, limit+1, !export)
		if err != nil {
			miniAppError(w, deps.Log, "schedule unavailable", err)
			return
		}
		truncated := len(items) > limit
		if export {
			if truncated {
				http.Error(w, "calendar is too large; select a game", http.StatusUnprocessableEntity)
				return
			}
			w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="cs2-predictor.ics"`)
			_, _ = w.Write([]byte(scheduleCalendar(items, now)))
			return
		}
		items = items[:min(len(items), limit)]
		entries := make([]scheduleEntryDTO, 0, len(items))
		for _, item := range items {
			entries = append(entries, scheduleEntryDTO{
				Game: string(item.Game), Event: item.Event, First: item.First, Second: item.Second,
				StartsAt: item.StartsAt, Status: string(item.Status), PollURL: common.TelegramMessageURL(chatID.Value, item.MessageID, item.TopicID),
			})
		}
		writeJSON(w, scheduleDTO{Entries: entries, Truncated: truncated})
	})
}

func scheduleChat(ctx context.Context, userID common.UserID, selected *common.ChatID, authz MiniAppAuthorizer) (*common.ChatID, error) {
	if selected == nil || selected.Value == userID.Value {
		return &common.ChatID{Value: userID.Value}, nil
	}
	membership, ok := authz.(scheduleMembership)
	if !ok || selected.Value >= 0 {
		return nil, nil
	}
	member, err := membership.IsMember(ctx, *selected, userID)
	if err != nil || !member {
		return nil, err
	}
	return selected, nil
}

func scheduleCalendar(items []scoring.ScheduledPrediction, now time.Time) string {
	const date = "20060102T150405Z"
	escape := strings.NewReplacer("\\", "\\\\", "\r\n", "\\n", "\r", "\\n", "\n", "\\n", ",", "\\,", ";", "\\;")
	var output strings.Builder
	line := func(value string) {
		offset := 0
		for i := range value {
			if i-offset >= 72 {
				output.WriteString(value[offset:i])
				output.WriteString("\r\n ")
				offset = i
			}
		}
		output.WriteString(value[offset:])
		output.WriteString("\r\n")
	}
	for _, value := range []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//CS2 Predictor//Schedule//EN", "CALSCALE:GREGORIAN"} {
		line(value)
	}
	for _, item := range items {
		line("BEGIN:VEVENT")
		line("UID:" + item.MatchID.Value.String() + "@cs2predictor")
		line("DTSTAMP:" + now.UTC().Format(date))
		line("SEQUENCE:" + strconv.FormatInt(max(0, min(item.Version, math.MaxInt32)), 10))
		line("DTSTART:" + item.StartsAt.UTC().Format(date))
		if item.Status == competition.MatchPostponed {
			line("STATUS:TENTATIVE")
		}
		teams := [2]string{strings.TrimSpace(item.First), strings.TrimSpace(item.Second)}
		for i, team := range teams {
			if team == "" {
				teams[i] = "TBD"
			}
		}
		summary := teams[0] + " vs " + teams[1]
		if teams[0] == "TBD" && teams[1] == "TBD" && strings.TrimSpace(item.Event) != "" {
			summary = item.Event + " · " + summary
		}
		line("SUMMARY:" + escape.Replace(summary))
		line("DESCRIPTION:" + escape.Replace(item.Event))
		line("END:VEVENT")
	}
	line("END:VCALENDAR")
	return output.String()
}
