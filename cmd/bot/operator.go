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

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/app"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/oddsmodel"
	"cs2predictor/internal/platform/common"
)

func isOddsResearchCommand(command string) bool {
	return command == "audit-internal-odds" || command == "export-odds-training"
}

func runOddsResearchCommand(ctx context.Context, dsn string, poolSize int, args []string) error {
	pool, err := connectDatabase(ctx, dsn, poolSize)
	if err != nil {
		return fmt.Errorf("connect database for odds research: %w", err)
	}
	defer pool.Close()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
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
	slog.Info("event recap replay accepted", "eventId", event, "chatId", group, "operation", operation)
	return nil
}

func auditInternalOdds(ctx context.Context, odds *pg.OddsRepository, command string, args []string) error {
	if len(args) < 2 || len(args) > 3 {
		return fmt.Errorf("usage: bot %s FROM UNTIL [CS2|DOTA2] (YYYY-MM-DD UTC)", command)
	}
	game := competition.GameCS2
	if len(args) == 3 {
		game = competition.GameCode(args[2])
		if game != competition.GameCS2 && game != competition.GameDota2 {
			return fmt.Errorf("unknown game %q", game)
		}
	}
	from, err := time.Parse(time.DateOnly, args[0])
	if err != nil {
		return err
	}
	until, err := time.Parse(time.DateOnly, args[1])
	if err != nil {
		return err
	}
	if !until.After(from) || until.Sub(from) > 366*24*time.Hour || until.After(time.Now()) {
		return fmt.Errorf("evaluation period must be historical and span at most 366 days")
	}
	history, err := odds.OddsModelHistory(ctx, game, oddsmodel.TrainingStart(oddsmodel.TrainingCutoff(from.Add(-oddsmodel.PrematchHorizon))), until, true)
	if err != nil {
		return err
	}
	if command == "export-odds-training" {
		return oddsmodel.ExportTraining(os.Stdout, history, from)
	}
	return json.NewEncoder(os.Stdout).Encode(oddsmodel.Evaluate(history, from, oddsmodel.MinTeamMaps))
}
