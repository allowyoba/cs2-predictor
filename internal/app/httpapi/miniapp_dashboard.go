package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync/atomic"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"

	"golang.org/x/sync/errgroup"
)

// The Mini App's dashboard: one person's own numbers, and nothing that is
// not already in this bot's database.
//
// Every figure here comes from the same tables the Telegram screens read,
// so the app and the bot can never disagree about how somebody is doing.
// Nothing is modelled, estimated or filled in: a figure the database
// can't produce is absent from the response rather than approximated,
// which is the Mini App spec's own first rule.

// MiniAppStats is the read side of the dashboard.
type MiniAppStats interface {
	UserStats(ctx context.Context, userID common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, error)
	UserPredictions(ctx context.Context, userID common.UserID, limit int) ([]scoring.UserPrediction, error)
	UserTeamBias(ctx context.Context, userID common.UserID, limit int) ([]scoring.TeamBias, error)
	// AvailableUserMonths backs the Results screen's period picker — the
	// same months the bot's DM period menu offers, so the two never
	// disagree about which windows have any data behind them.
	AvailableUserMonths(ctx context.Context, userID common.UserID) ([]scoring.StatsMonth, error)
	UserChatStats(ctx context.Context, userID common.UserID) ([]scoring.UserChatStanding, error)
}

type scopedMiniAppPredictions interface {
	ScopedUserPredictions(context.Context, common.UserID, competition.GameCode, *common.ChatID, int) ([]scoring.UserPrediction, error)
}

type personalBestStreakReader interface {
	PersonalBestStreak(context.Context, common.UserID, competition.GameCode, *common.ChatID) (int, error)
}

// MiniAppNames resolves the name this person is known by inside the bot.
//
// The Mini App sits next to leaderboards that call somebody by their chosen
// nickname; greeting them by their Telegram first name instead makes the
// app look like it is about somebody else. Optional: without it the app
// falls back to the name Telegram sent with the launch.
type MiniAppNames interface {
	Nickname(ctx context.Context, userID common.UserID) (*string, error)
	UserProfile(ctx context.Context, userID common.UserID) (*chat.UserProfile, error)
}

// MiniAppPrefs reads the deployment-wide settings the app honours.
//
// The crest source is one answer for everybody, set by an operator: which
// pictures this bot shows is a decision about the product, and the same
// team looking different depending on who opened the app isn't a
// preference, it is an inconsistency.
type MiniAppPrefs interface {
	BotSetting(ctx context.Context, key common.BotSettingKey) (string, error)
}

// MiniAppAccessChecker answers whether this person may open the app at
// all.
type MiniAppAccessChecker interface {
	MiniAppAccess(ctx context.Context, userID common.UserID) (*chat.MiniAppAccess, error)
	RequestMiniAppAccess(ctx context.Context, userID common.UserID, at time.Time) (bool, error)
}

// MiniAppLocales reads personal language preferences, independent of managed chats.
type MiniAppLocales interface {
	UserLocale(ctx context.Context, userID common.UserID) (*common.LocaleCode, error)
}

// MiniAppDeps supplies the authenticated Mini App endpoints. Optional ports keep
// their defaults; missing authentication dependencies disable personal endpoints.
type MiniAppDeps struct {
	AdminActions chat.AdminActionLog
	YearRanking  scoring.Repository
	Elections    election.Store
	BotSettings  common.BotSettings
	Locales      MiniAppLocales
	Donations    MiniAppDonation
	BotToken     string
	Stats        MiniAppStats
	Access       MiniAppAccessChecker
	RunTx        func(context.Context, func(context.Context) error) error
	// Logos serves the mirrored game logos the rail draws.
	Logos MiniAppLogos
	// Names resolves the display name the rest of the bot uses.
	Names MiniAppNames
	// Prefs is this person's own settings; nil leaves the defaults.
	Prefs MiniAppPrefs
	// Operators are the root administrators (DEPLOY_NOTIFY_CHAT_IDS).
	// They are exempt from the access grant: they are who approves it.
	Operators []int64
	Clock     common.Clock
	Log       *slog.Logger
}

// summaryDTO is the headline block: what somebody has done overall.
type summaryDTO struct {
	AI          *common.AIComparison `json:"ai,omitempty"`
	Predictions int                  `json:"predictions"`
	Correct     int                  `json:"correct"`
	Exact       int                  `json:"exact"`
	Accuracy    int                  `json:"accuracy"`
	Points      int                  `json:"points"`
	Tournaments int                  `json:"tournaments"`
}

type efficiencyDTO struct {
	Percent     int `json:"percent"`
	Points      int `json:"points"`
	Possible    int `json:"possible"`
	Predictions int `json:"predictions"`
}

func efficiencyOf(e *scoring.PointEfficiency) *efficiencyDTO {
	if e == nil || e.Possible <= 0 {
		return nil
	}
	return &efficiencyDTO{Percent: e.Percent(), Points: e.Points, Possible: e.Possible, Predictions: e.Predictions}
}

// formDTO is the recent-results strip and the streaks around it.
type formDTO struct {
	Efficiency    *efficiencyDTO `json:"efficiency,omitempty"`
	CurrentStreak int            `json:"current_streak"`
	BestStreak    int            `json:"best_streak"`
	Recent        []bool         `json:"recent"`
}

// trendDTO compares two adjacent windows. Absent — not zeroed — when there
// is no earlier window to compare against, because "no change" and "no
// history" are different answers and only one of them is true.
type trendDTO struct {
	CurrentAccuracy  int `json:"current_accuracy"`
	PreviousAccuracy int `json:"previous_accuracy"`
	DeltaPP          int `json:"delta_pp"`
	CurrentSample    int `json:"current_sample"`
	PreviousSample   int `json:"previous_sample"`
}

// gameDTO is one game's own record, for somebody who plays more than one.
type gameDTO struct {
	Efficiency *efficiencyDTO `json:"efficiency,omitempty"`
	Game       string         `json:"game"`
	// Logo is the publisher's own logo, mirrored here; empty until it has
	// been, and the app names the game in words instead.
	Logo          string    `json:"logo,omitempty"`
	Predictions   int       `json:"predictions"`
	Accuracy      int       `json:"accuracy"`
	CurrentStreak int       `json:"current_streak"`
	Recent        []bool    `json:"recent,omitempty"`
	Trend         *trendDTO `json:"trend,omitempty"`
}

// teamDTO is how well somebody reads one team.
type teamDTO struct {
	Team        string `json:"team"`
	Game        string `json:"game,omitempty"`
	Accuracy    int    `json:"accuracy"`
	Predictions int    `json:"predictions"`
}

// biasDTO is how often somebody backs a team against how often it won the
// same matches. Both rates are over the matches this person voted
// on, so the comparison is about their reading rather than about the
// team's record in games they never saw.
type biasDTO struct {
	Team     string `json:"team"`
	Game     string `json:"game,omitempty"`
	Matches  int    `json:"matches"`
	PickRate int    `json:"pick_rate"`
	WinRate  int    `json:"win_rate"`
	Accuracy int    `json:"accuracy"`
	// BiasPP is positive when backed more often than they won.
	BiasPP int `json:"bias_pp"`
}

// chatRefDTO is one chat the person plays in, for the filter bar. Carries
// its id because the filter travels back as a query parameter, and a title
// isn't a key — two chats may well be called the same thing.
type chatRefDTO struct {
	ID          int64                  `json:"id"`
	Title       string                 `json:"title"`
	Predictions int                    `json:"predictions"`
	ActiveGames []competition.GameCode `json:"-"`
}

type dashboardDTO struct {
	User struct {
		ID          int64  `json:"id"`
		DisplayName string `json:"display_name"`
		PhotoURL    string `json:"photo_url,omitempty"`
		Locale      string `json:"locale"`
		// LogoSource is "provider" or "hltv": which crests this
		// deployment shows. The app sends it back when it fetches the team
		// list, which keeps that endpoint public and cacheable while the
		// decision stays in one place.
		LogoSource string `json:"logo_source"`
	} `json:"user"`
	Summary summaryDTO `json:"summary"`
	Form    formDTO    `json:"form"`
	Trend   *trendDTO  `json:"trend,omitempty"`
	// Games and Chats are deliberately NOT narrowed by the current scope:
	// they are what the filter bar is built from, and a filter that
	// removes its own options as soon as you use one is a trap.
	Games []gameDTO    `json:"games"`
	Chats []chatRefDTO `json:"chats"`
	// Best and Worst are the two ends of the same ranking, both inside the
	// current scope. Naming only the teams somebody reads well answers
	// half a question: the useful half is usually the other one.
	Best  []teamDTO `json:"best_teams"`
	Worst []teamDTO `json:"worst_teams"`
	// Teams is the whole ranking rather than its two ends, for the plot
	// that shows accuracy against sample size: the point of that chart is
	// the spread, and a chart of the extremes has no spread to show.
	Teams []teamDTO `json:"teams"`
	// Bias is the teams whose pick rate is furthest from their win rate,
	// in either direction. Neither direction is a mistake; the gap is an
	// observation.
	Bias []biasDTO `json:"bias"`
}

// accessDTO is what the app is told about its own right to be open.
type accessDTO struct {
	Status string `json:"status"`
	// Operator is true for the root administrators, who never need a
	// grant. The app uses it to hide the "request access" affordance.
	Operator bool `json:"operator"`
}

// dashboardHandler serves GET /api/miniapp/v1/me/dashboard.
//
// Every figure here answers the same question as every other figure here,
// because they are all built from the one scope the request carried. The
// rail's own options are the exception, and say so.
func dashboardHandler(deps MiniAppDeps, active MiniAppActive) http.Handler {
	var dashboardsInFlight atomic.Int64
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Overlap reads for an isolated request without amplifying DB concurrency under load.
		overlap := dashboardsInFlight.Add(1) == 1
		defer dashboardsInFlight.Add(-1)
		rail, scoped, overall, err := dashboardOverview(r.Context(), deps.Stats, user.ID, selected, overlap)
		if err != nil {
			miniAppError(w, deps.Log, "statistics unavailable", err)
			return
		}

		now := deps.Clock.Now()
		insights := scoring.BuildPersonalInsights(scoped, now)
		if len(scoped) == scoring.InsightsMaxPredictions {
			if repo, ok := deps.Stats.(personalBestStreakReader); ok {
				longest, err := repo.PersonalBestStreak(r.Context(), user.ID, selected.Game, selected.ChatID)
				if err != nil {
					miniAppError(w, deps.Log, "best streak unavailable", err)
					return
				}
				insights.LongestStreak = longest
			}
		}

		var body dashboardDTO
		body.User.ID = user.ID.Value
		body.User.Locale = string(user.Locale)
		body.User.DisplayName = deps.displayName(r.Context(), user)
		body.User.PhotoURL = user.Profile.PhotoURL
		body.User.LogoSource = "provider"
		if deps.Prefs != nil {
			if value, err := deps.Prefs.BotSetting(r.Context(), common.CrestSourceKey); err == nil && value == common.CrestSourceHLTV {
				body.User.LogoSource = common.CrestSourceHLTV
			}
		}
		if overall != nil {
			body.Summary = summaryDTO{
				Predictions: overall.Predictions, Correct: overall.CorrectPredictions,
				Exact: overall.ExactPredictions, Accuracy: overall.AccuracyPercent(),
				Points: overall.Points, Tournaments: overall.Tournaments,
			}
		}
		body.Form = formDTO{
			Efficiency:    efficiencyOf(insights.Efficiency),
			CurrentStreak: insights.CurrentStreak, BestStreak: insights.LongestStreak,
			Recent: insights.RecentForm,
		}
		body.Trend = trendOf(insights)
		body.Games = gameBreakdown(rail, selected, now)
		rankedTeams := scoring.TeamAccuracyOf(scoped)
		body.Best, body.Worst = teamExtremes(rankedTeams)
		body.Teams = teamSpread(rankedTeams)
		body.Bias = teamBias(r.Context(), deps, user.ID, selected)
		if chats, err := chatRefs(r.Context(), active, user.ID); err == nil {
			body.Chats = chats
			body.Games = includeActiveGames(body.Games, chats, selected)
		} else {
			// The filter bar losing its chat list isn't worth failing the
			// whole screen over; the rest of the dashboard is intact.
			deps.Log.Error("chat list unavailable", miniAppErrorType(err))
		}
		if active != nil {
			attachGameLogos(r.Context(), deps, body.Games)
		}
		writeJSON(w, body)
	})
}

func dashboardOverview(ctx context.Context, stats MiniAppStats, userID common.UserID, selected scope, overlap bool) (rail, scoped []scoring.UserPrediction, overall *scoring.UserStanding, err error) {
	readPredictions := func(ctx context.Context) error {
		var readErr error
		rail, scoped, readErr = loadDashboardPredictions(ctx, stats, userID, selected)
		if readErr != nil {
			return fmt.Errorf("prediction history: %w", readErr)
		}
		return nil
	}
	readSummary := func(ctx context.Context) error {
		var readErr error
		overall, readErr = readUserStatsSummary(ctx, stats, userID, selected.period(scoring.AllTime()))
		return readErr
	}
	if overlap {
		reads, readCtx := errgroup.WithContext(ctx)
		reads.Go(func() error { return readPredictions(readCtx) })
		reads.Go(func() error { return readSummary(readCtx) })
		err = reads.Wait()
	} else if err = readPredictions(ctx); err == nil {
		err = readSummary(ctx)
	}
	return rail, scoped, overall, err
}

type userStatsSummaryReader interface {
	UserStatsSummary(context.Context, common.UserID, scoring.StatsPeriod) (*scoring.UserStanding, error)
}

func readUserStatsSummary(ctx context.Context, stats scoring.PersonalRepository, userID common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, error) {
	if reader, ok := stats.(userStatsSummaryReader); ok {
		return reader.UserStatsSummary(ctx, userID, period)
	}
	return stats.UserStats(ctx, userID, period)
}

func loadDashboardPredictions(ctx context.Context, stats MiniAppStats, userID common.UserID, selected scope) (rail, scoped []scoring.UserPrediction, err error) {
	if repo, ok := stats.(scopedMiniAppPredictions); ok {
		rail, err = repo.ScopedUserPredictions(ctx, userID, "", selected.ChatID, scoring.InsightsMaxPredictions)
		if err != nil || selected.Game == "" {
			return rail, rail, err
		}
		// A short rail already contains the complete chat history.
		if len(rail) < scoring.InsightsMaxPredictions {
			return rail, selected.filterPredictions(rail), nil
		}
		scoped, err = repo.ScopedUserPredictions(ctx, userID, selected.Game, selected.ChatID, scoring.InsightsMaxPredictions)
		return rail, scoped, err
	}
	rail, err = stats.UserPredictions(ctx, userID, scoring.InsightsMaxPredictions)
	return rail, selected.filterPredictions(rail), err
}

// gameBreakdown is the rail: every discipline this person plays, whatever
// the current filter says, but narrowed by the chat filter — a chat that
// only follows one game genuinely has only one discipline to offer.
func gameBreakdown(all []scoring.UserPrediction, selected scope, now time.Time) []gameDTO {
	byChat := scope{ChatID: selected.ChatID}.filterPredictions(all)
	out := make([]gameDTO, 0, 4)
	for _, entry := range scoring.SplitByGame(byChat, now) {
		game := gameDTO{
			Efficiency:    efficiencyOf(entry.Insights.Efficiency),
			Game:          string(entry.Game),
			CurrentStreak: entry.Insights.CurrentStreak,
			Recent:        entry.Insights.RecentForm,
			Trend:         trendOf(entry.Insights),
		}
		game.Predictions, game.Accuracy = recordOf(entry.Insights)
		out = append(out, game)
	}
	return out
}

func includeActiveGames(games []gameDTO, chats []chatRefDTO, selected scope) []gameDTO {
	known := make(map[string]bool, len(games))
	for _, game := range games {
		known[game.Game] = true
	}
	for _, chat := range chats {
		if !selected.keepsChat(common.ChatID{Value: chat.ID}) {
			continue
		}
		for _, game := range chat.ActiveGames {
			code := string(game)
			if !known[code] {
				known[code] = true
				games = append(games, gameDTO{Game: code})
			}
		}
	}
	return games
}

// attachGameLogos fills in each discipline's own logo. Best effort: a
// missing picture leaves the game named in words, which is what the rail
// showed before any of this existed.
func attachGameLogos(ctx context.Context, deps MiniAppDeps, games []gameDTO) {
	if deps.Logos == nil {
		return
	}
	digests, err := deps.Logos.GameLogoDigests(ctx)
	if err != nil {
		return
	}
	for i := range games {
		games[i].Logo = gameLogoURL(competition.GameCode(games[i].Game), digests[competition.GameCode(games[i].Game)])
	}
}

// teamExtremes names the teams somebody reads best and worst, from the
// same ranking. The worst end is read off the bottom rather than resorted,
// so a team can't appear in both lists with different numbers.
func teamExtremes(ranked []scoring.TeamAccuracy) (best, worst []teamDTO) {
	// With too few teams to have two ends, there is one list and it is the
	// ranking: splitting three teams into "best" and "worst" invents a
	// verdict the sample can't support.
	if len(ranked) < 2*scoring.InsightsTeamLimit {
		half := len(ranked) / 2
		return renderTeamAccuracy(ranked[:half]), reverse(renderTeamAccuracy(ranked[half:]))
	}
	return renderTeamAccuracy(ranked[:scoring.InsightsTeamLimit]), reverse(renderTeamAccuracy(ranked[len(ranked)-scoring.InsightsTeamLimit:]))
}

// teamSpread is the whole ranking, for the accuracy-against-sample plot.
// Bounded so one person with a long history cannot make this payload the
// heaviest thing the app loads.
func teamSpread(ranked []scoring.TeamAccuracy) []teamDTO {
	return renderTeamAccuracy(ranked[:min(len(ranked), teamSpreadLimit)])
}

func renderTeamAccuracy(ranked []scoring.TeamAccuracy) []teamDTO {
	out := make([]teamDTO, 0, len(ranked))
	for _, team := range ranked {
		out = append(out, teamDTO{
			Team: team.TeamName, Game: string(team.Game), Accuracy: team.AccuracyPercent(), Predictions: team.Predictions,
		})
	}
	return out
}

const teamSpreadLimit = 40

type scopedTeamBiasReader interface {
	ScopedUserTeamBias(context.Context, common.UserID, competition.GameCode, *common.ChatID, int) ([]scoring.TeamBias, error)
}

// teamBias reads the pick-rate comparison and keeps the teams furthest
// from their own win rate, in both directions.
//
// Best effort: this is one extra query behind one block of one screen, and
// failing the whole dashboard over it would trade a chart for everything
// else on the page.
func teamBias(ctx context.Context, deps MiniAppDeps, userID common.UserID, selected scope) []biasDTO {
	var rows []scoring.TeamBias
	var err error
	if repo, ok := deps.Stats.(scopedTeamBiasReader); ok {
		rows, err = repo.ScopedUserTeamBias(ctx, userID, selected.Game, selected.ChatID, biasReadLimit)
	} else if selected.ChatID == nil {
		rows, err = deps.Stats.UserTeamBias(ctx, userID, biasReadLimit)
	}
	if err != nil {
		if deps.Log != nil {
			deps.Log.Warn("team bias unavailable", miniAppErrorType(err))
		}
		return nil
	}
	kept := make([]biasDTO, 0, len(rows))
	for _, row := range rows {
		if row.Matches < scoring.TeamBiasMinMatches || !selected.keepsGame(row.Game) {
			continue
		}
		kept = append(kept, biasDTO{
			Team: row.TeamName, Game: string(row.Game), Matches: row.Matches,
			PickRate: row.PickRatePercent(), WinRate: row.WinRatePercent(),
			Accuracy: row.AccuracyPercent(), BiasPP: row.BiasPP(),
		})
	}
	sort.SliceStable(kept, func(a, b int) bool {
		return abs(kept[a].BiasPP) > abs(kept[b].BiasPP)
	})
	if len(kept) > biasShownLimit {
		kept = kept[:biasShownLimit]
	}
	return kept
}

const (
	biasReadLimit  = 60
	biasShownLimit = 8
)

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// reverse puts the worst-read team first in its own list, so both tables
// read top-down as "most notable first".
func reverse(teams []teamDTO) []teamDTO {
	for i, j := 0, len(teams)-1; i < j; i, j = i+1, j-1 {
		teams[i], teams[j] = teams[j], teams[i]
	}
	return teams
}

// chatRefs lists the chats the filter bar can choose between.
func chatRefs(ctx context.Context, active MiniAppActive, userID common.UserID) ([]chatRefDTO, error) {
	if active == nil {
		return nil, nil
	}
	standings, err := active.UserPredictionChats(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]chatRefDTO, 0, len(standings))
	for _, standing := range standings {
		out = append(out, chatRefDTO{
			ID: standing.ChatID.Value, Title: standing.ChatTitle, Predictions: standing.Predictions, ActiveGames: standing.ActiveGames,
		})
	}
	return out, nil
}

// accessHandler serves GET /api/miniapp/v1/me/access and POST .../request:
// the app's own "may I be here" question, and the way to ask.
func accessHandler(deps MiniAppDeps) http.Handler {
	return withMiniAppAuthAllowingClosed(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		required, err := common.MiniAppApprovalRequired(r.Context(), deps.BotSettings)
		if err != nil {
			miniAppError(w, deps.Log, "access policy lookup failed", err)
			return
		}
		if r.Method == http.MethodPost && required {
			if _, err := deps.Access.RequestMiniAppAccess(r.Context(), user.ID, deps.Clock.Now()); err != nil {
				miniAppError(w, deps.Log, "could not record the request", err)
				return
			}
		}
		status, operator, err := miniAppStatus(r.Context(), deps, user.ID)
		if err != nil {
			miniAppError(w, deps.Log, "access lookup failed", err)
			return
		}
		writeJSON(w, accessDTO{Status: string(status), Operator: operator})
	})
}

// trendOf renders the comparison only when there is an earlier window to
// compare against — see PersonalInsights.Trend.
func trendOf(insights scoring.PersonalInsights) *trendDTO {
	delta, ok := insights.Trend()
	if !ok {
		return nil
	}
	return &trendDTO{
		CurrentAccuracy: insights.Recent.AccuracyPercent(), PreviousAccuracy: insights.Previous.AccuracyPercent(),
		DeltaPP: delta, CurrentSample: insights.Recent.Predictions, PreviousSample: insights.Previous.Predictions,
	}
}

// recordOf sums the two windows into one record, which is what a per-game
// row shows.
func recordOf(insights scoring.PersonalInsights) (predictions, accuracy int) {
	predictions = insights.Recent.Predictions + insights.Previous.Predictions
	correct := insights.Recent.Correct + insights.Previous.Correct
	return predictions, scoring.PeriodSummary{Correct: correct, Predictions: predictions}.AccuracyPercent()
}

// displayName is the same name the leaderboards use: the nickname
// somebody chose, then whatever the bot stored for them, and only then the
// name Telegram sent with this launch. A person who renamed themselves in
// the bot and is greeted by their Telegram name in the app reasonably
// concludes the app is showing somebody else's numbers.
func (d MiniAppDeps) displayName(ctx context.Context, user authenticatedUser) string {
	if d.Names != nil {
		if nickname, err := d.Names.Nickname(ctx, user.ID); err == nil && nickname != nil && *nickname != "" {
			return *nickname
		}
		if profile, err := d.Names.UserProfile(ctx, user.ID); err == nil && profile != nil && profile.DisplayName != "" {
			return profile.DisplayName
		}
	}
	return displayNameOf(user.Profile)
}

func displayNameOf(profile InitDataUser) string {
	name := profile.FirstName
	if profile.LastName != "" {
		name += " " + profile.LastName
	}
	if name == "" {
		name = profile.Username
	}
	return name
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// Personal data: never cached by anything between here and the phone.
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, body)
}

// writeJSONBody writes the body with the headers already decided by the
// caller — used where the status code is set first.
func writeJSONBody(w http.ResponseWriter, body any) {
	_ = json.NewEncoder(w).Encode(body)
}

// Upstream errors can include the request, personal data or a full URL.
func miniAppErrorType(err error) slog.Attr {
	return slog.String("error_type", fmt.Sprintf("%T", err))
}

func miniAppError(w http.ResponseWriter, log *slog.Logger, message string, err error) {
	if log != nil {
		log.Error("mini app request failed", "reason", message, miniAppErrorType(err))
	}
	http.Error(w, message, http.StatusInternalServerError)
}

// miniAppStatus resolves one person's standing: operators are always in.
func miniAppStatus(ctx context.Context, deps MiniAppDeps, userID common.UserID) (chat.MiniAppStatus, bool, error) {
	for _, operator := range deps.Operators {
		if operator == userID.Value {
			return chat.MiniAppGranted, true, nil
		}
	}
	required, err := common.MiniAppApprovalRequired(ctx, deps.BotSettings)
	if err != nil {
		return "", false, err
	}
	if !required {
		return chat.MiniAppGranted, false, nil
	}
	access, err := deps.Access.MiniAppAccess(ctx, userID)
	if err != nil {
		return "", false, err
	}
	if access == nil {
		return "", false, nil
	}
	return access.Status, false, nil
}

// errMiniAppUnavailable marks a deployment that did not wire these
// endpoints at all.
var errMiniAppUnavailable = errors.New("mini app API is not configured")
