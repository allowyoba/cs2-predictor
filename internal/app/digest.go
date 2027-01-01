package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

const (
	monthlyReportType = "MONTHLY"
	annualReportType  = "ANNUAL"
)

// ScheduledReportStore persists report idempotency markers. Claim must use
// the transaction carried in ctx when one exists.
type ScheduledReportStore interface {
	// Claimed is a cheap, non-transactional pre-check so callers can skip
	// expensive report computation once a period is already claimed,
	// instead of only discovering that after doing all the work. It is
	// purely an optimization: Claim itself is still the atomic source of
	// truth, so a race between Claimed and Claim can at worst cause one
	// redundant computation, never a duplicate report.
	Claimed(ctx context.Context, chatID common.ChatID, reportType, periodKey string) (bool, error)
	Claim(ctx context.Context, chatID common.ChatID, reportType, periodKey string) (bool, error)
}

type DigestStore interface {
	DigestChats(context.Context) ([]chat.Settings, error)
	ScheduleDigest(context.Context, common.DigestJob) error
	PendingDigests(context.Context, time.Time) ([]common.DigestJob, error)
	ClaimDigest(context.Context, common.DigestJob) (bool, error)
}

// DigestScheduler creates automatic leaderboard digests. Delivery itself goes
// through the transactional outbox, so a Telegram outage can't lose a report.
type DigestScheduler struct {
	Odds interface {
		OddsLeaderboardPeriod(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error)
	}
	Scoring  scoring.Repository
	Insights scoring.AnnualInsightsRepository
	Store    DigestStore
	Outbox   common.Outbox
	// Switches decides which chats asked for these reports at all.
	Switches common.NotifySwitchboard
	Lock     common.ClusterLock
	Clock    common.Clock
	RunTx    TxRunner
	Log      *slog.Logger
}

const digestLock = "cs2predictor:scheduled-digests"

func (d *DigestScheduler) Dispatch(ctx context.Context) {
	d.run(ctx, digestLock, func(ctx context.Context, now time.Time) error {
		return errors.Join(d.schedule(ctx, now), d.preparePending(ctx, now))
	})
}

func (d *DigestScheduler) Schedule(ctx context.Context) {
	d.run(ctx, "cs2predictor:plan-digests", d.schedule)
}

func (d *DigestScheduler) PreparePending(ctx context.Context) {
	d.run(ctx, digestLock, d.preparePending)
}

func (d *DigestScheduler) run(ctx context.Context, key string, fn func(context.Context, time.Time) error) {
	_, err := d.Lock.Execute(ctx, key, func(ctx context.Context) error {
		return fn(ctx, d.Clock.Now())
	})
	if err != nil {
		d.Log.Error("scheduled digest failed", "reason", common.OperationalFailure(err))
	}
}

func (d *DigestScheduler) schedule(ctx context.Context, now time.Time) error {
	chats, err := d.Store.DigestChats(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, settings := range chats {
		if job, due := closedPeriod(settings, now); due {
			if err := d.Store.ScheduleDigest(ctx, job); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (d *DigestScheduler) preparePending(ctx context.Context, now time.Time) error {
	var failures []error
	pending, err := d.Store.PendingDigests(ctx, now)
	if err != nil {
		return err
	}
	for _, job := range pending {
		if err := d.prepare(ctx, job); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (d *DigestScheduler) prepare(ctx context.Context, job common.DigestJob) error {
	wanted, err := (NotifyGate{Switches: d.Switches}).ChatWants(ctx, job.ChatID, common.ChatNotifyDigests)
	if err != nil || !wanted {
		return err
	}
	switch job.Kind {
	case annualReportType:
		date, err := time.Parse("2006", job.Key)
		if err != nil {
			return err
		}
		return d.enqueueAnnual(ctx, job, date.Year())
	case monthlyReportType:
		date, err := time.Parse("2006-01", job.Key)
		if err != nil {
			return err
		}
		return d.enqueueMonthly(ctx, job, date.Year(), date.Month())
	default:
		return errors.New("unknown digest period")
	}
}

func closedPeriod(settings chat.Settings, now time.Time) (common.DigestJob, bool) {
	local := now.In(chat.ZoneOrDefault(settings.Timezone))
	year, month, due := dueMonthlyDigest(local)
	if !due {
		return common.DigestJob{}, false
	}
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, local.Location())
	job := common.DigestJob{ChatID: settings.ChatID, TopicID: settings.DefaultTopicID,
		Kind: monthlyReportType, Key: fmt.Sprintf("%04d-%02d", year, month), From: from, Until: from.AddDate(0, int(month), 0)}
	if month == time.December {
		job.Kind = annualReportType
		job.Key = fmt.Sprintf("%04d", year)
	}
	return job, true
}

// Keep the local 20:00 delivery time, after the entire period has closed.
func dueMonthlyDigest(local time.Time) (int, time.Month, bool) {
	if local.Day() > 7 || local.Day() == 1 && local.Hour() < 20 {
		return 0, 0, false
	}
	prev := time.Date(local.Year(), local.Month(), 0, 0, 0, 0, 0, local.Location())
	return prev.Year(), prev.Month(), true
}

// digestTopN is how many standings a digest ever shows — every call site
// wants the top 3, so this stays a constant rather than a parameter until an
// actual second caller needs a different cutoff.
const digestTopN = 3

func digestTop(rows []scoring.UserStanding) []common.DigestStanding {
	n := digestTopN
	if len(rows) < n {
		n = len(rows)
	}
	out := make([]common.DigestStanding, 0, n)
	for _, row := range rows[:n] {
		out = append(out, common.DigestStanding{
			DisplayName: row.DisplayName,
			Rank:        row.Rank,
			Points:      row.Points,
			Predictions: row.Predictions,
			Accuracy:    row.AccuracyPercent(),
		})
	}
	return out
}

func betterAccuracy(a, b scoring.UserStanding) bool {
	// Compare ratios without floating point so ties are deterministic and
	// rounding to a display percentage can't accidentally change the winner.
	lhs := int64(a.CorrectPredictions) * int64(b.Predictions)
	rhs := int64(b.CorrectPredictions) * int64(a.Predictions)
	if lhs != rhs {
		return lhs > rhs
	}
	if a.CorrectPredictions != b.CorrectPredictions {
		return a.CorrectPredictions > b.CorrectPredictions
	}
	if a.Predictions != b.Predictions {
		return a.Predictions > b.Predictions
	}
	if a.Points != b.Points {
		return a.Points > b.Points
	}
	return a.UserID.Value < b.UserID.Value
}

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func buildAnnualHighlights(rows []scoring.UserStanding, specials scoring.AnnualSpecials) common.AnnualHighlightsNotification {
	var out common.AnnualHighlightsNotification
	if len(rows) == 0 {
		return out
	}

	finalByUser := make(map[int64]scoring.UserStanding, len(rows))
	for _, row := range rows {
		finalByUser[row.UserID.Value] = row
	}

	// Comeback: biggest positive climb after the user's first representative
	// sample. Users with fewer than AnnualComebackMinPredictions are already
	// excluded by the repository query.
	bestImprovement := 0
	var bestComeback *scoring.ComebackBaseline
	var bestComebackFinal scoring.UserStanding
	for i := range specials.ComebackBaselines {
		baseline := specials.ComebackBaselines[i]
		final, ok := finalByUser[baseline.UserID.Value]
		if !ok {
			continue
		}
		improvement := baseline.Rank - final.Rank
		if improvement <= 0 {
			continue
		}
		if bestComeback == nil || improvement > bestImprovement ||
			(improvement == bestImprovement && (final.Rank < bestComebackFinal.Rank ||
				(final.Rank == bestComebackFinal.Rank && final.Points > bestComebackFinal.Points) ||
				(final.Rank == bestComebackFinal.Rank && final.Points == bestComebackFinal.Points && final.UserID.Value < bestComebackFinal.UserID.Value))) {
			copyBaseline := baseline
			bestComeback = &copyBaseline
			bestComebackFinal = final
			bestImprovement = improvement
		}
	}
	if bestComeback != nil {
		out.Comeback = &common.AnnualComebackNotification{
			DisplayName: bestComeback.DisplayName,
			StartRank:   bestComeback.Rank,
			FinalRank:   bestComebackFinal.Rank,
		}
	}

	// Sniper: best correctness rate, but only after a meaningful sample.
	var sniper *scoring.UserStanding
	for i := range rows {
		row := rows[i]
		if row.Predictions < scoring.AnnualSniperMinPredictions {
			continue
		}
		if sniper == nil || betterAccuracy(row, *sniper) {
			copyRow := row
			sniper = &copyRow
		}
	}
	if sniper != nil {
		out.Sniper = &common.AnnualUserMetricNotification{
			DisplayName: sniper.DisplayName,
			Value:       sniper.AccuracyPercent(),
			Predictions: sniper.Predictions,
			Accuracy:    sniper.AccuracyPercent(),
		}
	}

	// Expert: the largest absolute number of correctly predicted outcomes.
	var expert *scoring.UserStanding
	for i := range rows {
		row := rows[i]
		if row.CorrectPredictions <= 0 {
			continue
		}
		if expert == nil || row.CorrectPredictions > expert.CorrectPredictions ||
			(row.CorrectPredictions == expert.CorrectPredictions && betterAccuracy(row, *expert)) {
			copyRow := row
			expert = &copyRow
		}
	}
	if expert != nil {
		out.Expert = &common.AnnualUserMetricNotification{
			DisplayName: expert.DisplayName,
			Value:       expert.CorrectPredictions,
			Predictions: expert.Predictions,
			Accuracy:    expert.AccuracyPercent(),
		}
	}

	// Exact: most exact-score predictions. Overall accuracy is a tie-breaker,
	// never the primary criterion for this nomination.
	var exact *scoring.UserStanding
	for i := range rows {
		row := rows[i]
		if row.ExactPredictions <= 0 {
			continue
		}
		if exact == nil || row.ExactPredictions > exact.ExactPredictions ||
			(row.ExactPredictions == exact.ExactPredictions && betterAccuracy(row, *exact)) {
			copyRow := row
			exact = &copyRow
		}
	}
	if exact != nil {
		out.Exact = &common.AnnualUserMetricNotification{
			DisplayName: exact.DisplayName,
			Value:       exact.ExactPredictions,
			Predictions: exact.Predictions,
		}
	}

	if specials.LongestStreak != nil && specials.LongestStreak.Streak > 0 {
		out.Streak = &common.AnnualUserMetricNotification{
			DisplayName: specials.LongestStreak.DisplayName,
			Value:       specials.LongestStreak.Streak,
		}
	}
	if specials.BestTeamSynergy != nil && specials.BestTeamSynergy.Predictions >= scoring.AnnualTeamMinPredictions {
		out.TeamSynergy = &common.AnnualTeamSynergyNotification{
			DisplayName: specials.BestTeamSynergy.DisplayName,
			TeamName:    specials.BestTeamSynergy.TeamName,
			Correct:     specials.BestTeamSynergy.Correct,
			Predictions: specials.BestTeamSynergy.Predictions,
			Accuracy:    specials.BestTeamSynergy.AccuracyPercent(),
		}
	}
	return out
}

func (d *DigestScheduler) enqueueMonthly(ctx context.Context, job common.DigestJob, year int, month time.Month) error {
	monthRows, err := d.Scoring.Leaderboard(ctx, job.ChatID, scoring.ForMonth(year, month))
	if err != nil {
		return err
	}
	// No activity in the month means no unsolicited empty message. We still
	// claim the period below so the scheduler doesn't reconsider it every minute.
	active, err := d.hasRankingActivity(ctx, job.ChatID, scoring.ForMonth(year, month), monthRows)
	if err != nil {
		return err
	}
	if !active {
		return d.claim(ctx, job, "", "")
	}
	yearRows, err := d.Scoring.Leaderboard(ctx, job.ChatID, scoring.YearThrough(year, month))
	if err != nil {
		return err
	}

	n := common.MonthlyDigestNotification{
		ChatID: job.ChatID.Value, TopicID: job.TopicID, Revision: job.Revision,
		Year: year, Month: int(month), MonthStandings: digestTop(monthRows), YearStandings: digestTop(yearRows),
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return d.claim(ctx, job, "telegram.monthly-digest", string(payload))
}

func (d *DigestScheduler) enqueueAnnual(ctx context.Context, job common.DigestJob, year int) error {
	yearRows, err := d.Scoring.Leaderboard(ctx, job.ChatID, scoring.ForYear(year))
	if err != nil {
		return err
	}
	active, err := d.hasRankingActivity(ctx, job.ChatID, scoring.ForYear(year), yearRows)
	if err != nil {
		return err
	}
	if !active {
		return d.claim(ctx, job, "", "")
	}
	decemberRows, err := d.Scoring.Leaderboard(ctx, job.ChatID, scoring.ForMonth(year, time.December))
	if err != nil {
		return err
	}

	predictions := 0
	for _, row := range yearRows {
		predictions += row.Predictions
	}
	var specials scoring.AnnualSpecials
	if d.Insights != nil {
		specials, err = d.Insights.AnnualSpecials(ctx, job.ChatID, year)
		if err != nil {
			return err
		}
	}
	n := common.AnnualDigestNotification{
		ChatID: job.ChatID.Value, TopicID: job.TopicID, Revision: job.Revision, Year: year,
		DecemberStandings: digestTop(decemberRows), YearStandings: digestTop(yearRows),
		Participants: len(yearRows), Predictions: predictions,
		Highlights: buildAnnualHighlights(yearRows, specials),
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return d.claim(ctx, job, "telegram.annual-digest", string(payload))
}

func (d *DigestScheduler) claim(ctx context.Context, job common.DigestJob, eventType, payload string) error {
	return d.RunTx(ctx, func(tx context.Context) error {
		claimed, err := d.Store.ClaimDigest(tx, job)
		if err != nil || !claimed || eventType == "" {
			return err
		}
		aggregate := fmt.Sprintf("%d:%s:%s", job.ChatID.Value, job.Kind, job.Key)
		_, err = d.Outbox.Enqueue(tx, "TELEGRAM_CHAT", aggregate, eventType, payload)
		return err
	})
}

func (d *DigestScheduler) hasRankingActivity(ctx context.Context, id common.ChatID, period scoring.StatsPeriod, standard []scoring.UserStanding) (bool, error) {
	policy := prediction.DefaultOddsPolicy()
	if store, ok := d.Odds.(prediction.OddsPolicyStore); ok {
		p, err := store.OddsPolicy(ctx, id)
		if err != nil {
			return false, err
		}
		policy = p
	}
	if policy.ShowStandard() && len(standard) > 0 {
		return true, nil
	}
	if d.Odds == nil || !policy.ShowOdds() {
		return false, nil
	}
	rows, err := d.Odds.OddsLeaderboardPeriod(ctx, id, period)
	return len(rows) > 0, err
}
