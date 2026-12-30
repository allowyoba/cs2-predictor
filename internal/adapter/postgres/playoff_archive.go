package postgres

import (
	"context"
	"errors"

	"cybersport-predictor/internal/domain/competition"
	"github.com/jackc/pgx/v5"
)

type PlayoffArchive interface {
	ArchivedPlayoffs(context.Context, competition.GameCode, []string) ([]competition.PlayoffReference, error)
}

type ArchiveReport struct {
	Candidates int   `json:"candidates"`
	Confirmed  int   `json:"confirmed"`
	Updated    int64 `json:"updated"`
}

const missingRounds = `
 SELECT m.id,g.code AS game,e.external_id AS event,s.external_id AS stage,m.external_id AS match_id
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id AND e.provider_id=m.provider_id
 JOIN event_stage s ON s.id=m.stage_id AND s.event_id=e.id AND s.provider_id=e.provider_id
 JOIN game g ON g.id=e.game_id JOIN data_provider d ON d.id=m.provider_id
 WHERE e.status='FINISHED' AND m.playoff_round='' AND m.playoff_slot=0
 AND lower(trim(s.name)) IN ('playoff','playoffs') AND d.code='PANDASCORE'
 AND g.code IN ('CS2','DOTA2') AND m.external_id ~ '^[1-9][0-9]{0,17}$'`

func verifiedRound(old, ref competition.PlayoffReference) bool {
	return old.Event == ref.Event && old.Stage == ref.Stage && ref.Round.Code != "" && ref.Round.Slot >= 0 && ref.Round.Slot <= 99
}

func (r *CompetitionRepository) BackfillPlayoffs(ctx context.Context, archive PlayoffArchive, apply bool) (ArchiveReport, error) {
	var result ArchiveReport
	rows, err := r.pool.Query(ctx, missingRounds+" ORDER BY g.code,m.external_id LIMIT 2000")
	if err != nil {
		return result, err
	}
	refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (competition.PlayoffReference, error) {
		var ref competition.PlayoffReference
		err := row.Scan(nil, &ref.Game, &ref.Event, &ref.Stage, &ref.Match)
		return ref, err
	})
	if err != nil {
		return result, err
	}
	result.Candidates = len(refs)
	var games, events, stages, matches, rounds []string
	var slots []int
	for len(refs) > 0 {
		game := refs[0].Game
		ids := make([]string, 0, 50)
		batch := make(map[string]competition.PlayoffReference)
		for len(refs) > 0 && refs[0].Game == game && len(ids) < cap(ids) {
			ref := refs[0]
			refs = refs[1:]
			ids = append(ids, ref.Match)
			batch[ref.Match] = ref
		}
		confirmed, err := archive.ArchivedPlayoffs(ctx, game, ids)
		if err != nil {
			return result, err
		}
		for _, ref := range confirmed {
			old, ok := batch[ref.Match]
			if !ok || ref.Game != game {
				return result, errors.New("unexpected playoff archive record")
			}
			delete(batch, ref.Match)
			if !verifiedRound(old, ref) {
				continue
			}
			games = append(games, string(game))
			events = append(events, ref.Event)
			stages = append(stages, ref.Stage)
			matches = append(matches, ref.Match)
			rounds = append(rounds, ref.Round.Code)
			slots = append(slots, ref.Round.Slot)
		}
	}
	result.Confirmed = len(matches)
	if !apply || result.Confirmed == 0 {
		return result, nil
	}
	// Re-check the identities and empty slots at write time. Scores are never rewritten.
	tag, err := r.pool.Exec(ctx, `WITH candidates AS (`+missingRounds+`),
 verified AS (SELECT * FROM unnest($1::text[],$2::text[],$3::text[],$4::text[],$5::text[],$6::integer[])
  AS v(game,event,stage,match_id,round_code,slot))
 UPDATE esport_match m SET playoff_round=v.round_code,playoff_slot=v.slot
 FROM candidates c JOIN verified v USING(game,event,stage,match_id)
 WHERE m.id=c.id AND m.playoff_round='' AND m.playoff_slot=0`, games, events, stages, matches, rounds, slots)
	result.Updated = tag.RowsAffected()
	return result, err
}
