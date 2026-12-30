package app

import (
	"slices"

	"cybersport-predictor/internal/domain/competition"
)

// A partial repeat cannot amend the last confirmed result for the same fixture.
func incompleteFinalRepeat(previous *competition.Match, incoming competition.Match) bool {
	return previous != nil && previous.Status == competition.MatchFinished && incoming.Status == competition.MatchFinished &&
		previous.Score != nil && previous.Format.IsFinalScore(*previous.Score) && incoming.Score == nil &&
		previous.ID == incoming.ID && previous.EventID == incoming.EventID && previous.ExternalID == incoming.ExternalID &&
		previous.Format == incoming.Format && sameProviderTeam(previous.FirstTeam, incoming.FirstTeam) &&
		sameProviderTeam(previous.SecondTeam, incoming.SecondTeam)
}

func unchangedFinalSnapshot(previous *competition.Match, incoming competition.Match) bool {
	if previous == nil || previous.Status != competition.MatchFinished || incoming.Status != competition.MatchFinished ||
		previous.Score == nil || incoming.Score == nil || *previous.Score != *incoming.Score {
		return false
	}
	return sameFinalSnapshotMetadata(*previous, incoming) &&
		sameProviderTeamDetails(previous.FirstTeam, incoming.FirstTeam) &&
		sameProviderTeamDetails(previous.SecondTeam, incoming.SecondTeam) &&
		slices.Equal(previous.Maps, incoming.Maps) && slices.Equal(previous.Streams, incoming.Streams)
}

func sameFinalSnapshotMetadata(previous, incoming competition.Match) bool {
	return previous.ID == incoming.ID && previous.EventID == incoming.EventID && previous.ExternalID == incoming.ExternalID &&
		previous.Format == incoming.Format && previous.Round == incoming.Round && sameOptionalString(previous.Stage, incoming.Stage) &&
		sameOptionalString(previous.StageExternalID, incoming.StageExternalID) &&
		sameOptionalTime(previous.ScheduledAt, incoming.ScheduledAt) &&
		sameOptionalTime(previous.ActualStartedAt, incoming.ActualStartedAt) &&
		(incoming.FinishedAt == nil || sameOptionalTime(previous.FinishedAt, incoming.FinishedAt))
}

func sameOptionalString(previous, incoming *string) bool {
	if previous == nil || incoming == nil {
		return previous == incoming
	}
	return *previous == *incoming
}

func sameProviderTeamDetails(previous, incoming *competition.Team) bool {
	if previous == nil || incoming == nil {
		return previous == incoming
	}
	// The catalog retains enrichment and omitted provider details on a save.
	return previous.ID == incoming.ID && previous.ExternalID == incoming.ExternalID && previous.Name == incoming.Name &&
		(incoming.Location == "" || previous.Location == incoming.Location) &&
		(incoming.LogoURL == "" || previous.LogoURL == incoming.LogoURL)
}
