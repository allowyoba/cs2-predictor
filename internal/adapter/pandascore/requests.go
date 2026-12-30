package pandascore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/quota"
)

type RequestBudget interface {
	ReserveRequest(ctx context.Context, tokenHash, resourceKey, routeKey string, deadlineCheck bool) (int64, error)
	ObserveRemaining(ctx context.Context, ticket int64, remaining int) error
	Cooldown(ctx context.Context, tokenHash string, until time.Time) error
}

var cs2GamesPath = regexp.MustCompile(`^/csgo/matches/[0-9]+/games$`)

var ErrRequestBudget = competition.ErrProviderQuota

func (p *Provider) MatchForDeadline(ctx context.Context, game competition.GameCode, externalID string) (competition.Match, error) {
	if _, err := strconv.ParseUint(externalID, 10, 64); err != nil {
		return competition.Match{}, fmt.Errorf("invalid PandaScore match ID: %w", err)
	}
	body, _, err := p.get(ctx, p.config.BaseURL+"/matches/"+externalID, true)
	if err != nil {
		return competition.Match{}, err
	}
	var dto matchDTO
	if err := json.Unmarshal(body, &dto); err != nil {
		return competition.Match{}, fmt.Errorf("decode PandaScore match: %w", err)
	}
	if strconv.FormatInt(dto.ID, 10) != externalID || dto.Status == "" {
		return competition.Match{}, errors.New("unexpected PandaScore match response")
	}
	return mapMatch(dto, game), nil
}

func (p *Provider) get(ctx context.Context, resource string, deadlineCheck bool) ([]byte, http.Header, error) {
	token := strings.TrimSpace(p.config.Token)
	if token == "" {
		return nil, nil, errors.New("pandascore token is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resource, nil)
	if err != nil {
		return nil, nil, common.SafeRequestError(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	hash := sha256.Sum256([]byte(token))
	tokenHash := hex.EncodeToString(hash[:])
	resourceHash := sha256.Sum256([]byte(tokenHash + ":" + req.URL.RequestURI()))
	resourceKey := "resource:" + hex.EncodeToString(resourceHash[:])
	routeKey := ""
	path, _, _ := strings.Cut(strings.TrimPrefix(resource, p.config.BaseURL), "?")
	if cs2GamesPath.MatchString(path) {
		routeKey = "resource:cs2-games:" + tokenHash
	}
	ticket, err := p.reserve(ctx, tokenHash, resourceKey, routeKey, deadlineCheck)
	if err != nil {
		return nil, nil, err
	}
	client := *p.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, common.SafeRequestError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if err := p.observeAccess(ctx, routeKey, resp); err != nil {
		return nil, nil, err
	}
	if err := p.observeQuota(ctx, tokenHash, resourceKey, resp); err != nil {
		return nil, nil, err
	}
	if err := p.recordRemaining(ctx, ticket, resp); err != nil {
		return nil, nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, nil, fmt.Errorf("%w: HTTP %d", ErrRequestBudget, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, nil, fmt.Errorf("pandascore returned HTTP %d", resp.StatusCode)
	}
	const maxResponse = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, nil, common.SafeRequestError(err)
	}
	if len(body) > maxResponse {
		return nil, nil, fmt.Errorf("pandascore response exceeded %d bytes", maxResponse)
	}
	return body, resp.Header, nil
}

func (p *Provider) reserve(ctx context.Context, tokenHash, resourceKey, routeKey string, deadlineCheck bool) (int64, error) {
	if p.Budget == nil {
		return 0, nil
	}
	ticket, err := p.Budget.ReserveRequest(ctx, tokenHash, resourceKey, routeKey, deadlineCheck)
	if err != nil {
		return 0, fmt.Errorf("reserve PandaScore request budget: %w", err)
	}
	if ticket == 0 {
		return 0, ErrRequestBudget
	}
	return ticket, nil
}

func (p *Provider) recordRemaining(ctx context.Context, ticket int64, resp *http.Response) error {
	if p.Budget == nil {
		return nil
	}
	remaining, err := strconv.ParseUint(strings.TrimSpace(resp.Header.Get("X-Rate-Limit-Remaining")), 10, 31)
	// A zero balance is handled by the shared cooldown, including Retry-After.
	if err != nil {
		remaining = 0
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := p.Budget.ObserveRemaining(save, ticket, int(remaining)); err != nil {
		return fmt.Errorf("save PandaScore remaining quota: %w", err)
	}
	return nil
}

func (p *Provider) observeQuota(ctx context.Context, tokenHash, resourceKey string, resp *http.Response) error {
	if p.Budget == nil {
		return nil
	}
	now := p.now()
	var until time.Time
	key := tokenHash
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || strings.TrimSpace(resp.Header.Get("X-Rate-Limit-Remaining")) == "0":
		key = "account"
		until = now.Add(time.Hour)
	case resp.StatusCode == http.StatusUnauthorized:
		until = now.Add(time.Minute)
	case resp.StatusCode == http.StatusServiceUnavailable:
		// An unavailable resource does not imply account-wide exhaustion.
		key = resourceKey
	default:
		return nil
	}
	retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(retryAfter, 10, 32); err == nil {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if reset, err := http.ParseTime(retryAfter); err == nil {
		until = reset
		if until.Before(now) {
			until = now
		}
	}
	if until.IsZero() {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return p.Budget.Cooldown(saveCtx, key, until)
}

func (p *Provider) observeAccess(ctx context.Context, routeKey string, resp *http.Response) error {
	if resp.StatusCode == http.StatusForbidden && routeKey != "" && p.Budget != nil {
		now := p.now()
		until := quota.RetryAt(strings.TrimSpace(resp.Header.Get("Retry-After")), now, 24*time.Hour)
		if until.Before(now.Add(24 * time.Hour)) {
			until = now.Add(24 * time.Hour)
		}
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := p.Budget.Cooldown(save, routeKey, until); err != nil {
			return err
		}
	}
	return nil
}
