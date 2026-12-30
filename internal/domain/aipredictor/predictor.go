// Package aipredictor manages an immutable virtual participant's forecasts.
package aipredictor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

var ErrStale = errors.New("match changed before AI forecast was saved")

var ErrIncompleteResponse = errors.New("incomplete model response")
var ErrProviderRejected = errors.New("AI provider refused the request")
var ErrInvalidAnswer = errors.New("invalid model answer")

const Model = "nvidia/nemotron-3.5-super-vl:free"
const Profile = "prematch-v5"
const FastRetryProfile = "prematch-v5-fast-retry"

var ErrOutputLimit = fmt.Errorf("%w: output limit", ErrIncompleteResponse)
var ErrChoiceCount = fmt.Errorf("%w: choice count", ErrIncompleteResponse)
var ErrContentFiltered = fmt.Errorf("%w: content filtered", ErrProviderRejected)

type Candidate struct {
	FastRetry bool
	MatchID   common.MatchID
	Modes     []competition.PointsMode
}
type Input struct {
	Profile     string                   `json:"profile"`
	ObservedAt  time.Time                `json:"observed_at"`
	AttemptedAt time.Time                `json:"-"`
	Match       competition.Match        `json:"match"`
	Event       competition.Event        `json:"event"`
	Allowed     []competition.MatchScore `json:"allowed_scores"`
	Points      [][]int                  `json:"points_by_pick_and_result"`
	Context     json.RawMessage          `json:"context"`
	Missing     []string                 `json:"missing"`
}
type Answer struct {
	Confidence *int     `json:"confidence"`
	ReasonEN   string   `json:"reason_en,omitempty"`
	First      int      `json:"first"`
	Second     int      `json:"second"`
	Reason     string   `json:"reason"`
	Facts      []string `json:"facts"`
	Missing    []string `json:"missing"`
}

func (a Answer) Validate(in Input) error {
	if a.Confidence != nil && (*a.Confidence < 0 || *a.Confidence > 100) {
		return fmt.Errorf("invalid exact-score confidence")
	}
	if len(a.ReasonEN) > 1600 {
		return fmt.Errorf("invalid English explanation")
	}
	if a.Facts == nil || a.Missing == nil || len(a.Reason) == 0 || len(a.Reason) > 1600 || len(a.Facts) > 20 || len(a.Missing) > 20 {
		return fmt.Errorf("invalid forecast explanation")
	}
	for _, score := range in.Allowed {
		if score.First == a.First && score.Second == a.Second {
			return nil
		}
	}
	return fmt.Errorf("forecast score outside allowed choices")
}

type Provider interface {
	Predict(context.Context, Input) (Answer, error)
}
type Store interface {
	Candidates(context.Context, time.Time) ([]Candidate, error)
	Context(context.Context, competition.Match, time.Time) (json.RawMessage, error)
	BeginAttempt(context.Context, common.MatchID, time.Time) (bool, error)
	Save(context.Context, Input, Answer, time.Time) error
	Enroll(context.Context, time.Time) error
}
