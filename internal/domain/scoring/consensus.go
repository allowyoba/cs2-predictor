package scoring

import "cybersport-predictor/internal/domain/competition"

// The denominator includes the viewer. A plurality isn't a majority.
type PollConsensus struct {
	Total     int                 `json:"total"`
	SameScore int                 `json:"same_score"`
	Majority  competition.Outcome `json:"majority,omitempty"`
	Votes     int                 `json:"votes,omitempty"`
	Agreed    bool                `json:"agreed"`
}

func Consensus(total, same, first, second int, pick competition.MatchScore) *PollConsensus {
	if total < 2 || same < 1 || same > total || first < 0 || second < 0 || first+second > total {
		return nil
	}
	c := &PollConsensus{Total: total, SameScore: same}
	switch {
	case first > total/2:
		c.Majority, c.Votes = competition.OutcomeFirst, first
	case second > total/2:
		c.Majority, c.Votes = competition.OutcomeSecond, second
	case total-first-second > total/2:
		c.Majority, c.Votes = competition.OutcomeDraw, total-first-second
	}
	c.Agreed = c.Majority == pick.Outcome()
	return c
}
