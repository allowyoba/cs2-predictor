package pandascore

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/competition"
)

// ArchivedPlayoffs uses a single ordinary request. It never fetches maps or team data.
func (p *Provider) ArchivedPlayoffs(ctx context.Context, game competition.GameCode, ids []string) ([]competition.PlayoffReference, error) {
	spec, ok := specFor(game)
	if !ok || len(ids) == 0 || len(ids) > p.config.PageSize || len(ids) > 50 || p.Budget == nil {
		return nil, errors.New("invalid archive batch")
	}
	wanted := make(map[int64]bool, len(ids))
	for _, id := range ids {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != id || wanted[n] {
			return nil, errors.New("invalid archive match identifier")
		}
		wanted[n] = true
	}
	path := spec.endpoint("/"+spec.pathPrefix+"/matches", "filter[id]="+strings.Join(ids, ","))
	matches, err := fetchPages[matchDTO](ctx, p, path, 1)
	if err != nil {
		return nil, err
	}
	return archiveReferences(game, wanted, matches)
}

func archiveReferences(game competition.GameCode, wanted map[int64]bool, matches []matchDTO) ([]competition.PlayoffReference, error) {
	var refs []competition.PlayoffReference
	for _, m := range matches {
		if !wanted[m.ID] {
			return nil, errors.New("unexpected archive match")
		}
		delete(wanted, m.ID)
		if m.Tournament == nil || m.Name == nil || m.Serie.ID <= 0 || m.Tournament.ID <= 0 {
			continue
		}
		stage := strings.ToLower(strings.TrimSpace(m.Tournament.Name))
		if stage != "playoff" && stage != "playoffs" {
			continue
		}
		round := competition.ParsePlayoffRound(stage, *m.Name)
		if round.Code != "" {
			refs = append(refs, competition.PlayoffReference{Game: game, Event: strconv.FormatInt(m.Serie.ID, 10), Stage: strconv.FormatInt(m.Tournament.ID, 10), Match: strconv.FormatInt(m.ID, 10), Round: round})
		}
	}
	return refs, nil
}
