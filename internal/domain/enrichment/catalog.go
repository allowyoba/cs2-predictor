package enrichment

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"time"
)

type RankingCatalog interface {
	ImportRankedTeam(context.Context, Source, TeamIdentity) (common.TeamID, error)
}
type RankingRosters interface {
	ImportRankingRoster(context.Context, Source, TeamRanking) error
}

// RankingIdentityVerifier rechecks automatic roster mappings against independent rosters.
type RankingIdentityVerifier interface {
	FindVerifiedTeam(context.Context, Source, string, TeamIdentity, time.Time) (*common.TeamID, error)
	CandidateRosters(context.Context, []common.TeamID) (map[common.TeamID][]string, error)
}
