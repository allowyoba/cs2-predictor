package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/adapter/pandascore"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/common"
)

func runPlayoffArchive(ctx context.Context, dsn string, cfg app.Config, args []string) error {
	if len(args) > 1 || len(args) == 1 && args[0] != "--apply" {
		return fmt.Errorf("usage: bot backfill-playoffs [--apply]")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	access := pgx.ReadOnly
	if len(args) > 0 {
		access = pgx.ReadWrite
	}
	pool, err := connectDatabase(ctx, dsn, 2, access, nil)
	if err != nil {
		return fmt.Errorf("archive database unavailable: %w", err)
	}
	defer pool.Close()
	config := pandascore.DefaultConfig()
	config.BaseURL = cfg.PandaScore.BaseURL
	config.Token = cfg.PandaScore.Token
	src := pandascore.NewProvider(config, newHTTPClient(cfg.HTTP, true))
	src.Budget = pg.NewPandaScoreBudget(pool)
	result, err := pg.NewCompetitionRepository(pool).BackfillPlayoffs(ctx, src, len(args) == 1)
	if err != nil {
		return fmt.Errorf("playoff archive failed: %w", err)
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

func isOddsResearchCommand(command string) bool {
	return command == "audit-internal-odds" || command == "audit-prematch-features" || command == "export-odds-training"
}

func runOddsResearchCommand(ctx context.Context, dsn string, poolSize int, args []string) error {
	pool, err := connectDatabase(ctx, dsn, poolSize, pgx.ReadOnly, nil)
	if err != nil {
		return fmt.Errorf("connect database for odds research: %w", err)
	}
	defer pool.Close()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return fmt.Errorf("start read-only odds research: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return auditInternalOdds(pg.WithTx(ctx, tx), pg.NewOddsRepository(pool), args[0], args[1:])
}

func replayEventRecap(ctx context.Context, completion *app.EventCompletionService, args []string) error {
	if len(args) < 3 || len(args) > 5 || args[0] != "replay-event-recap" || (len(args) == 5 && args[4] != "--preview") {
		return fmt.Errorf("usage: bot replay-event-recap EVENT_UUID GROUP_CHAT_ID [OPERATION] [--preview]")
	}
	event, err := uuid.Parse(args[1])
	if err != nil {
		return fmt.Errorf("invalid event UUID: %w", err)
	}
	group, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil || group >= 0 {
		return fmt.Errorf("invalid group chat ID")
	}
	operation := "medal-recap-v1"
	preview := len(args) > 3 && args[len(args)-1] == "--preview"
	if len(args) > 3 && args[3] != "--preview" {
		operation = args[3]
	}
	payload, err := completion.ReplayChatRecap(ctx, common.EventID{Value: event}, common.ChatID{Value: group}, operation, preview)
	if err != nil {
		return err
	}
	if preview {
		fmt.Println(payload)
		return nil
	}
	slog.Info("event recap replay accepted")
	return nil
}

type oddsWindow struct {
	game         competition.GameCode
	from, until  time.Time
	atPoll       bool
	observedOnly bool
}

func trailingFlag(args []string, name string) ([]string, bool) {
	if len(args) == 0 || args[len(args)-1] != name {
		return args, false
	}
	return args[:len(args)-1], true
}

func parseOddsWindow(command string, args []string) (oddsWindow, error) {
	var q oddsWindow
	extra := " [--observed-only]"
	args, q.observedOnly = trailingFlag(args, "--observed-only")
	if command == "audit-prematch-features" {
		extra = " [--at-poll]" + extra
		args, q.atPoll = trailingFlag(args, "--at-poll")
	}
	if len(args) < 2 || len(args) > 3 {
		return q, fmt.Errorf("usage: bot %s FROM UNTIL [CS2|DOTA2]%s (YYYY-MM-DD UTC)", command, extra)
	}
	q.game = competition.GameCS2
	if len(args) == 3 {
		q.game = competition.GameCode(args[2])
		if q.game != competition.GameCS2 && q.game != competition.GameDota2 {
			return q, fmt.Errorf("unknown game %q", q.game)
		}
	}
	var err error
	if q.from, err = time.Parse(time.DateOnly, args[0]); err != nil {
		return q, err
	}
	if q.until, err = time.Parse(time.DateOnly, args[1]); err != nil {
		return q, err
	}
	if !q.until.After(q.from) || q.until.Sub(q.from) > 366*24*time.Hour || q.until.After(time.Now()) {
		return q, fmt.Errorf("evaluation period must be historical and span at most 366 days")
	}
	return q, nil
}

func (q oddsWindow) trainingStart(polls map[common.MatchID]oddsmodel.PollTime) time.Time {
	earliest := q.from.Add(-oddsmodel.PrematchHorizon)
	for _, p := range polls {
		if p.CreatedAt.Before(earliest) {
			earliest = p.CreatedAt
		}
	}
	return oddsmodel.TrainingStart(oddsmodel.TrainingCutoff(earliest))
}

func auditInternalOdds(ctx context.Context, odds *pg.OddsRepository, command string, args []string) error {
	q, err := parseOddsWindow(command, args)
	if err != nil {
		return err
	}
	var polls map[common.MatchID]oddsmodel.PollTime
	if q.atPoll {
		polls, err = odds.PollTimes(ctx, q.game, q.from, q.until)
		if err != nil {
			return err
		}
		if len(polls) == 0 {
			return json.NewEncoder(os.Stdout).Encode(oddsmodel.AuditPollFeatures(nil, q.from, q.game, oddsmodel.PrematchEvidence{}, polls))
		}
	}
	start := q.trainingStart(polls)
	loadHistory := odds.OddsModelHistory
	if q.observedOnly {
		loadHistory = odds.ObservedModelHistory
	}
	history, err := loadHistory(ctx, q.game, start, q.until, command != "audit-prematch-features")
	if err != nil {
		return err
	}
	if command == "audit-prematch-features" {
		evidence, err := odds.PrematchEvidence(ctx, q.game, start, q.until)
		if err != nil {
			return err
		}
		if q.atPoll {
			return json.NewEncoder(os.Stdout).Encode(oddsmodel.AuditPollFeatures(history, q.from, q.game, evidence, polls))
		}
		return json.NewEncoder(os.Stdout).Encode(oddsmodel.AuditFeatures(history, q.from, q.game, evidence))
	}
	if command == "export-odds-training" {
		return oddsmodel.ExportTraining(os.Stdout, history, q.from)
	}
	return json.NewEncoder(os.Stdout).Encode(oddsmodel.Evaluate(history, q.from, oddsmodel.MinTeamMaps))
}
