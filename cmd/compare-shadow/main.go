// Command compare-shadow reports paired losses from completed matches, without identifiers.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if len(os.Args) != 3 {
		usage()
	}
	from, a := time.Parse(time.DateOnly, os.Args[1])
	until, b := time.Parse(time.DateOnly, os.Args[2])
	if a != nil || b != nil || !until.After(from) {
		usage()
	}
	if run(from, until) != nil {
		fmt.Fprintln(os.Stderr, "comparison unavailable")
		os.Exit(1)
	}
}
func usage() {
	fmt.Fprintln(os.Stderr, "usage: compare-shadow START_DATE EXCLUSIVE_END_DATE (UTC YYYY-MM-DD)")
	os.Exit(2)
}
func run(from, until time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	report, err := pg.NewOddsRepository(pool).ShadowQuality(ctx, from, until)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(report)
}
