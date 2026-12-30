package shadow

import (
	"context"
	"cybersport-predictor/internal/domain/oddsmodel"
	"log/slog"
	"time"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/quota"
)

type Target struct {
	Observed               time.Time
	Lines                  []oddsmodel.WinnerLine
	ID                     common.MatchID
	A, B                   common.TeamID
	Home, Away, Game, Kind string
	Size                   int
	Start                  time.Time
}

type Store interface {
	SaveLinkAllowance(context.Context, quota.Allowance) error
	ShadowTargets(context.Context, time.Time, string) ([]Target, error)
	ShadowAccount(context.Context, string) (quota.Allowance, error)
	RecordShadowCatalog(context.Context, string, Target, time.Time, string) error
}

type Observer struct {
	Store   Store
	Catalog Catalog
	Lock    common.ClusterLock
	Log     *slog.Logger
}

func (o Observer) Dispatch(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	_, err := o.Lock.Execute(ctx, "shadow-catalog:"+o.Catalog.Source, o.sample)
	if err != nil {
		o.Log.Warn("shadow catalog unavailable", "provider", o.Catalog.Source)
	}
}

func (o Observer) Interval() time.Duration {
	if o.Catalog.Source == "ODDSLINK" {
		return 5 * time.Minute
	}
	return 15 * time.Minute
}

func (o Observer) sample(ctx context.Context) error {
	return o.sampleAt(ctx, time.Now().UTC())
}

func (o Observer) sampleAt(ctx context.Context, now time.Time) error {
	targets, err := o.Store.ShadowTargets(ctx, now, o.Catalog.Source)
	if err != nil || len(targets) == 0 {
		return err
	}
	groups, games := samplingGroups(targets, now, o.Catalog.Source)
	if len(games) == 0 {
		return nil
	}
	account, err := o.allowance(ctx)
	if err != nil || account.Remaining <= 0 {
		return err
	}
	for _, game := range games {
		if err := o.sampleGroup(ctx, game, groups[game], account); err != nil {
			return err
		}
	}
	return nil
}

func (o Observer) sampleGroup(ctx context.Context, game string, targets []Target, account quota.Allowance) error {
	result, err := o.Catalog.snapshot(ctx, game, account)
	if err != nil {
		return err
	}
	observed := result.Observed
	for _, t := range targets {
		if !observed.Before(t.Start) {
			continue
		}
		outcome := t.classify(result.Rows)
		if outcome == "matched" || outcome == "candidate" {
			t.Lines = t.winnerLines(result.Rows)
		}
		if err := o.Store.RecordShadowCatalog(ctx, o.Catalog.Source, t, observed, outcome); err != nil {
			return err
		}
	}
	return nil
}

func (t Target) classify(rows []Fixture) string {
	normalize := enrichment.NormalizeTeamName
	a, b := normalize(t.Home), normalize(t.Away)
	if a == "" || b == "" || a == b {
		return "ambiguous"
	}
	outcome := "missing"
	for _, row := range rows {
		if !t.matches(row, a, b) {
			continue
		}
		if outcome != "missing" {
			return "ambiguous"
		}
		outcome = "candidate"
		if t.Kind == "BEST_OF" && row.Game == t.Game && row.BestOf == t.Size && row.Start.Equal(t.Start) {
			outcome = "matched"
		}
	}
	return outcome
}

func (t Target) matches(row Fixture, a, b string) bool {
	if row.Game != "" && row.Game != t.Game || row.BestOf != 0 && row.BestOf != t.Size || row.Start.Sub(t.Start).Abs() > 5*time.Minute {
		return false
	}
	h, v := enrichment.NormalizeTeamName(row.Home), enrichment.NormalizeTeamName(row.Away)
	return a == h && b == v || a == v && b == h
}

// Fetch the earliest deadline first and share its response with other fixtures.
func samplingGroups(targets []Target, now time.Time, source string) (map[string][]Target, []string) {
	groups := map[string][]Target{}
	due := map[string]time.Time{}
	var games []string
	for _, t := range targets {
		if t.Game != "cs2" && t.Game != "dota2" {
			continue
		}
		if source != "ODDSLINK" || t.linkDue(now) {
			at, ok := due[t.Game]
			if !ok {
				games = append(games, t.Game)
			}
			if !ok || t.Start.Before(at) {
				due[t.Game] = t.Start
			}
		}
		t.Lines = nil
		groups[t.Game] = append(groups[t.Game], t)
	}
	if len(games) == 2 && due[games[1]].Before(due[games[0]]) {
		games[0], games[1] = games[1], games[0]
	}
	return groups, games
}
