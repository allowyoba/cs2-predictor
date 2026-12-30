package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

// teamMatchParticipantWindow bounds "recent" the same way
// screens_moderators.go's participantWindow does for moderator candidates:
// Telegram gives a bot no member list, so a plausible helper is someone who
// has voted in the chat lately, not everyone who ever has.
const teamMatchParticipantWindow = 90 * 24 * time.Hour

// teamMatchAskBatchSize bounds how many NEW helpers get asked per single
// trigger (one new poll in one chat) — spread out over however many polls
// a team keeps appearing in, rather than all at once.
const teamMatchAskBatchSize = 2

// TeamMatchService resolves teams missing a source ranking: accept a near-certain fuzzy
// match or open an operator review request.
//
// Chat votes only inform the decision. The same pipeline handles HLTV and Valve,
// keeping each source's mapping independent.
type TeamMatchService struct {
	Requests  enrichment.TeamMatchRepository
	Helpers   enrichment.TeamMatchHelperRepository
	Snapshots enrichment.SnapshotRepository
	Rankings  enrichment.RankingRepository
	Identity  enrichment.IdentityRepository
	// Sources lists every ranking feed this service should try to resolve
	// an unmatched team against — e.g. {SourceValveVRS, SourceHLTV} when
	// both are enabled. EnsureRequests checks each independently.
	Sources []enrichment.Source
	// Predictions is the plain repository (not *prediction.Service):
	// ChatParticipants is all this needs, the same minimal dependency
	// PollReminderService takes for the same "who plays in this chat"
	// question.
	Predictions prediction.Repository
	Chats       chat.Repository
	Outbox      common.Outbox
	Clock       common.Clock
	Log         *slog.Logger
	// OperatorChatIDs receive a single batched ping per sync run when new
	// requests were created — DEPLOY_NOTIFY_CHAT_IDS, reused rather than
	// introducing a second admin-contact list (see
	// Config.TeamMatchOperatorChatIDs).
	OperatorChatIDs []int64

	// pendingPingNames accumulates the external names of requests created
	// since the last FlushOperatorPings, so a sync run touching many teams
	// sends operators one combined message instead of flooding the admin
	// chat with one per request. EnsureRequests/SynchronizeMatches run
	// sequentially on one goroutine, so a plain mutex is enough.
	pendingPingMu    sync.Mutex
	pendingPingNames []string
}

// EnsureRequests is the entry point, called once per team per newly
// discovered match (see CompetitionSynchronization.fanOutNewPolls) — never
// per chat, since the fuzzy search and snapshot read are the same
// regardless of which chat the match is being announced to. Tries every
// configured Source independently (a team can be ambiguous on HLTV but
// already resolved on Valve VRS, or vice versa) and returns the pending
// request id for each Source that ended up needing review — never one for
// a Source the team was auto-accepted on, or isn't plausibly ranked by at
// all.
func (s *TeamMatchService) EnsureRequests(ctx context.Context, game competition.GameCode, team competition.Team) []common.RequestID {
	var pending []common.RequestID
	for _, source := range s.Sources {
		if !enrichment.RanksGame(source, game) {
			continue
		}
		id, err := s.ensureRequest(ctx, team, source)
		if err != nil {
			s.Log.Error("team match ensure-request failed", "team", team.Name, "source", source, "error", err)
			continue
		}
		if id != nil {
			pending = append(pending, *id)
		}
	}
	return pending
}

func (s *TeamMatchService) ensureRequest(ctx context.Context, team competition.Team, source enrichment.Source) (*common.RequestID, error) {
	if existing, err := s.Rankings.FindRanking(ctx, team.ID, source); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, nil // already resolved
	}

	snapshot, err := s.Snapshots.AllSnapshot(ctx, source)
	if err != nil {
		return nil, err
	}
	best, bestScore := bestSnapshotMatch(team.Name, snapshot)
	if bestScore < enrichment.FuzzyRequestThreshold {
		return nil, nil // not a plausible match — most likely just unranked
	}
	existing, err := s.Requests.FindByExternalName(ctx, source, best.Identity.Name)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return s.useExistingRequest(ctx, existing, team, bestScore)
	}

	if bestScore >= enrichment.FuzzyAutoAcceptThreshold {
		return nil, s.autoAccept(ctx, team.ID, source, best)
	}

	req := enrichment.TeamMatchRequest{
		ID: common.NewRequestID(), ExternalName: best.Identity.Name, Source: source,
		Status: enrichment.TeamMatchPending, BestTeamID: &team.ID, BestScore: bestScore, CreatedAt: s.Clock.Now(),
	}
	candidate := enrichment.TeamMatchCandidate{TeamID: team.ID, TeamName: team.Name, Score: bestScore, Kind: enrichment.CandidateKindFuzzy}
	if err := s.Requests.CreateRequest(ctx, req, []enrichment.TeamMatchCandidate{candidate}); err != nil {
		if !errors.Is(err, enrichment.ErrTeamMatchRequestExists) {
			return nil, err
		}
		existing, findErr := s.Requests.FindByExternalName(ctx, source, best.Identity.Name)
		if findErr != nil {
			return nil, findErr
		}
		return s.useExistingRequest(ctx, existing, team, bestScore)
	}
	s.notifyOperators(req)
	return &req.ID, nil
}

func (s *TeamMatchService) useExistingRequest(ctx context.Context, existing *enrichment.TeamMatchRequest, team competition.Team, score int) (*common.RequestID, error) {
	if existing == nil || existing.Status != enrichment.TeamMatchPending {
		return nil, nil
	}
	if err := s.addCompetingCandidate(ctx, existing.ID, team, score); err != nil {
		return nil, err
	}
	return &existing.ID, nil
}

// addCompetingCandidate offers team as an additional candidate on an
// already-existing request — a no-op if team is already one of its
// candidates (the same team fuzzy-matching the same external name again in
// a later match), or if the request already has MaxCandidatesPerRequest
// candidates (an operator can already see the ambiguity from those; a
// fourth near-identical option wouldn't help them decide).
func (s *TeamMatchService) addCompetingCandidate(ctx context.Context, requestID common.RequestID, team competition.Team, score int) error {
	_, candidates, err := s.Requests.FindRequest(ctx, requestID)
	if err != nil {
		return err
	}
	for _, c := range candidates {
		if c.TeamID == team.ID {
			return nil
		}
	}
	if len(candidates) >= enrichment.MaxCandidatesPerRequest {
		return nil
	}
	return s.Requests.AddCandidate(ctx, requestID, enrichment.TeamMatchCandidate{
		TeamID: team.ID, TeamName: team.Name, Score: score, Kind: enrichment.CandidateKindFuzzy,
	})
}

// autoAccept saves both the identity mapping and the ranking itself
// immediately, from the snapshot row already in hand — a team resolved
// this way shows up with its rank starting with the very poll that
// triggered the match, rather than waiting for the next scheduled sync.
func (s *TeamMatchService) autoAccept(ctx context.Context, teamID common.TeamID, source enrichment.Source, best enrichment.RankedTeam) error {
	externalID := best.Identity.ExternalID
	if externalID == "" {
		externalID = enrichment.NormalizeTeamName(best.Identity.Name)
	}
	owner, err := s.Identity.FindTeamByExternalID(ctx, source, externalID)
	if err != nil {
		return err
	}
	if owner != nil && *owner != teamID {
		return nil
	}
	if err := s.Identity.SaveIdentity(ctx, teamID, source, externalID, best.Identity.Name, enrichment.ConfidenceFuzzyName); err != nil {
		return err
	}
	return s.Rankings.SaveRanking(ctx, enrichment.NewTeamRanking(teamID, best))
}

// bestSnapshotMatch scores name against every cached entry (already scoped
// to one Source by the caller) and returns the highest-scoring one. The
// snapshot is at most a few hundred rows (see
// enrichment.SnapshotRepository's doc comment), so scoring all of them in
// Go on an occasional lookup like this is simpler than any SQL-side
// fuzzy-search scheme would be.
func bestSnapshotMatch(name string, snapshot []enrichment.RankedTeam) (enrichment.RankedTeam, int) {
	var best enrichment.RankedTeam
	bestScore := -1
	ambiguous := false
	for _, rt := range snapshot {
		score := enrichment.FuzzyNameScore(name, rt.Identity.Name)
		if score > bestScore {
			best, bestScore, ambiguous = rt, score, false
		} else if score == bestScore {
			ambiguous = true
		}
	}
	if bestScore < 0 || ambiguous {
		return enrichment.RankedTeam{}, 0
	}
	return best, bestScore
}

// notifyOperators records that req needs an operator's attention, for
// FlushOperatorPings to report once the current sync run is done — not one
// Telegram message per request created, which floods the admin chat when a
// single run (e.g. a big tournament's matches all landing at once)
// discovers many unmatched teams together.
func (s *TeamMatchService) notifyOperators(req enrichment.TeamMatchRequest) {
	s.pendingPingMu.Lock()
	s.pendingPingNames = append(s.pendingPingNames, req.ExternalName)
	s.pendingPingMu.Unlock()
}

// FlushOperatorPings sends every operator chat at most one message
// covering every team-match request created since the last flush, then
// clears the buffer — called once per sync run (see
// CompetitionSynchronization.SynchronizeMatches), never per request. A
// run that created no new requests sends nothing. Best effort: a failed
// enqueue is logged, never propagated, matching notifyOperators' previous
// behavior.
func (s *TeamMatchService) FlushOperatorPings(ctx context.Context) {
	s.pendingPingMu.Lock()
	names := s.pendingPingNames
	s.pendingPingNames = nil
	s.pendingPingMu.Unlock()
	if len(names) == 0 {
		return
	}
	for _, chatID := range s.OperatorChatIDs {
		n := common.TeamMatchOperatorPingNotification{ChatID: chatID, ExternalNames: names}
		payload, err := json.Marshal(n)
		if err != nil {
			s.Log.Error("team match operator notify marshal failed", "error", err)
			continue
		}
		if _, err := s.Outbox.Enqueue(ctx, "TEAM_MATCH_REQUEST", "batch", "telegram.team-match-operator-ping", string(payload)); err != nil {
			s.Log.Error("team match operator notify enqueue failed", "chatId", chatID, "error", err)
		}
	}
}

// AskChatHelpers asks up to teamMatchAskBatchSize eligible participants of
// chatID about requestID's current best candidate, bounded overall by
// enrichment.MaxCrowdAsksPerRequest — called once per subscribed chat a
// still-unresolved team's new poll goes out to (see
// CompetitionSynchronization.fanOutNewPolls), so a team that keeps
// appearing gets more chances to be resolved without ever exceeding the
// per-request or per-person caps.
func (s *TeamMatchService) AskChatHelpers(ctx context.Context, requestID common.RequestID, chatID common.ChatID, locale common.LocaleCode) error {
	req, candidates, err := s.Requests.FindRequest(ctx, requestID)
	if err != nil {
		return err
	}
	if req == nil || req.Status != enrichment.TeamMatchPending || len(candidates) == 0 {
		return nil
	}
	remaining := min(enrichment.MaxCrowdAsksPerRequest-req.CrowdAsksSent, teamMatchAskBatchSize)
	if remaining <= 0 {
		return nil
	}

	eligible, err := s.eligibleHelpersFor(ctx, chatID)
	if err != nil {
		return err
	}

	top := candidates[0] // FindRequest orders by score DESC
	asked := 0
	for _, userID := range eligible {
		if asked >= remaining {
			break
		}
		answered, err := s.Requests.HasResponded(ctx, requestID, userID)
		if err != nil {
			return err
		}
		if answered {
			continue
		}
		if err := s.ask(ctx, userID, *req, top, locale); err != nil {
			s.Log.Error("team match ask enqueue failed", "userId", userID.Value, "requestId", requestID.String(), "error", err)
			continue
		}
		asked++
	}
	if asked == 0 {
		return nil
	}
	return s.Requests.IncrementCrowdAsksSent(ctx, requestID, asked)
}

// eligibleHelpersFor narrows chatID's recent voters down to people the bot
// can DM and who haven't opted out or exhausted their lifetime
// quota — the three independent filters AskChatHelpers needs before it can
// pick anyone to ask.
func (s *TeamMatchService) eligibleHelpersFor(ctx context.Context, chatID common.ChatID) ([]common.UserID, error) {
	participants, err := s.Predictions.ChatParticipants(ctx, chatID, s.Clock.Now().Add(-teamMatchParticipantWindow))
	if err != nil {
		return nil, err
	}
	reachable, err := s.Chats.FilterDMReachable(ctx, participants)
	if err != nil {
		return nil, err
	}
	return s.Helpers.EligibleHelpers(ctx, reachable)
}

func (s *TeamMatchService) ask(ctx context.Context, userID common.UserID, req enrichment.TeamMatchRequest, candidate enrichment.TeamMatchCandidate, locale common.LocaleCode) error {
	n := common.TeamMatchAskNotification{
		UserID: userID.Value, RequestID: req.ID.String(), ExternalName: req.ExternalName,
		CandidateTeamID: candidate.TeamID.Value.String(), CandidateName: candidate.TeamName,
		Locale: string(locale),
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if _, err := s.Outbox.Enqueue(ctx, "TEAM_MATCH_REQUEST", req.ID.String(), "telegram.team-match-ask", string(payload)); err != nil {
		return err
	}
	return s.Helpers.RecordAsk(ctx, userID, s.Clock.Now())
}
