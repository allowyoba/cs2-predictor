package competition

// Only a complete snapshot may replace previously confirmed maps.
func CompleteMaps(maps []MapScore, score *MatchScore) bool {
	if score == nil || len(maps) == 0 || len(maps) != score.First+score.Second {
		return false
	}
	var wins MatchScore
	for i, m := range maps {
		if m.Position != i+1 || m.First < 0 || m.Second < 0 || m.First == m.Second {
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
