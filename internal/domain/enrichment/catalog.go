package enrichment

import (
	"context"
	"cs2predictor/internal/platform/common"
)

type RankingCatalog interface {
	ImportRankedTeam(context.Context, Source, TeamIdentity) (common.TeamID, error)
}
type RankingRosters interface {
	ImportRankingRoster(context.Context, Source, TeamRanking) error
}
