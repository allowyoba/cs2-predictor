package competition

// Only a complete snapshot may replace previously confirmed maps.
func (f SeriesFormat) CompleteMaps(maps []MapScore, score *MatchScore) bool {
	if score == nil || !f.IsFinalScore(*score) || len(maps) == 0 || len(maps) != score.First+score.Second {
		return false
	}
	var wins MatchScore
	for i, m := range maps {
		if f.IsFinalScore(wins) || m.Position != i+1 || m.First < 0 || m.Second < 0 || m.First == m.Second {
			return false
		}
		if m.First > m.Second {
			wins.First++
		} else {
			wins.Second++
		}
	}
	return wins == *score
}
