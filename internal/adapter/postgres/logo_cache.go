package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

// The local copy of every team crest — see enrichment.TeamLogoCache for
// why the bot serves them itself instead of pointing browsers at somebody
// else's CDN.

var _ enrichment.TeamLogoCache = (*EnrichmentRepository)(nil)

// A removed or replaced catalog URL immediately retires its cached derivatives.
const currentCrest = ` FROM team_logo_cache c JOIN team t ON t.id=c.team_id
 AND c.source_url<>'' AND c.source_url=CASE c.source WHEN 'HLTV' THEN t.hltv_logo_url WHEN 'PANDASCORE' THEN t.logo_url END `

// PendingLogos lists the crests the mirror doesn't have, or has from a
// URL the catalogue has since replaced.
//
// The two sources are unioned rather than queried separately so the
// per-pass cap means "this many requests", not "this many per source" —
// the cap exists to bound outbound traffic, and a cap that quietly doubles
// isn't a cap.
func (r *EnrichmentRepository) PendingLogos(ctx context.Context, limit int) ([]enrichment.TeamLogoNeed, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH wanted AS (
		    SELECT id AS team_id, 'PANDASCORE' AS source, logo_url AS url, updated_at
		      FROM team WHERE COALESCE(logo_url, '') <> ''
		    UNION ALL
		    SELECT id, 'HLTV', hltv_logo_url, updated_at
		      FROM team WHERE COALESCE(hltv_logo_url, '') <> ''
		)
		SELECT w.team_id, w.source, w.url, '', ''
		  FROM wanted w
		  LEFT JOIN team_logo_cache c ON c.team_id = w.team_id AND c.source = w.source
		 WHERE c.team_id IS NULL OR c.source_url IS DISTINCT FROM w.url
		 ORDER BY EXISTS (
		       SELECT 1 FROM match_team mt JOIN esport_match m ON m.id=mt.match_id
		       WHERE mt.team_id=w.team_id AND (m.status='RUNNING' OR
		         (m.status='NOT_STARTED' AND m.scheduled_at BETWEEN now() AND now()+interval '48 hours'))
		   ) DESC, w.updated_at DESC, w.team_id, w.source
		 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []enrichment.TeamLogoNeed
	for rows.Next() {
		var need enrichment.TeamLogoNeed
		var source string
		if err := rows.Scan(&need.TeamID.Value, &source, &need.SourceURL, &need.ETag, &need.LastModified); err != nil {
			return nil, err
		}
		need.Source = enrichment.Source(source)
		out = append(out, need)
	}
	return out, rows.Err()
}

func (r *EnrichmentRepository) SaveLogo(ctx context.Context, logo enrichment.TeamLogo) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		INSERT INTO team_logo_cache (team_id, source, source_url, content_type, bytes, digest, etag, last_modified, is_light, fetched_at, checked_at)
		SELECT id, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), $9, $10, $10
		FROM team WHERE id=$1 AND $3<>'' AND $3=CASE $2::text WHEN 'HLTV' THEN hltv_logo_url WHEN 'PANDASCORE' THEN logo_url END
		FOR SHARE
		ON CONFLICT (team_id, source) DO UPDATE SET
		  source_url = excluded.source_url, content_type = excluded.content_type,
		  bytes = excluded.bytes, digest = excluded.digest,
		  etag = excluded.etag, last_modified = excluded.last_modified,
		  is_light = excluded.is_light,
		  fetched_at = excluded.fetched_at, checked_at = excluded.checked_at WHERE team_logo_cache.fetched_at <= excluded.fetched_at`,
		logo.TeamID.Value, string(logo.Source), logo.SourceURL, logo.ContentType,
		logo.Bytes, logo.Digest, logo.ETag, logo.LastModified, logo.IsLight, logo.FetchedAt)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("crest changed during fetch")
	}
	return err
}

// StaleLogos finds crests worth re-asking about: a team with a match
// starting inside the window whose picture hasn't been checked lately.
//
// Ordered by how long it has been, so a pass always spends its budget on
// whatever is most out of date rather than re-checking the same few rows.
func (r *EnrichmentRepository) StaleLogos(ctx context.Context, notBefore time.Time, within time.Duration, limit int) ([]enrichment.TeamLogoNeed, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT c.team_id, c.source, c.source_url, COALESCE(c.etag, ''), COALESCE(c.last_modified, '')
		  `+currentCrest+` WHERE c.checked_at < $1
		   AND EXISTS (
		       SELECT 1
		         FROM match_team mt
		         JOIN esport_match m ON m.id = mt.match_id
		        WHERE mt.team_id = c.team_id
		          AND (m.status='RUNNING' OR (m.status='NOT_STARTED'
		          AND m.scheduled_at BETWEEN now() AND now() + $2::interval)))
		 ORDER BY c.checked_at
		 LIMIT $3`, notBefore, within.String(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []enrichment.TeamLogoNeed
	for rows.Next() {
		var need enrichment.TeamLogoNeed
		var source string
		if err := rows.Scan(&need.TeamID.Value, &source, &need.SourceURL, &need.ETag, &need.LastModified); err != nil {
			return nil, err
		}
		need.Source = enrichment.Source(source)
		out = append(out, need)
	}
	return out, rows.Err()
}

// TouchLogo records an unchanged answer.
func (r *EnrichmentRepository) TouchLogo(ctx context.Context, teamID common.TeamID, source enrichment.Source, at time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE team_logo_cache SET checked_at = $3 WHERE team_id = $1 AND source = $2`,
		teamID.Value, string(source), at)
	return err
}

func (r *EnrichmentRepository) FindLogo(ctx context.Context, teamID common.TeamID, source enrichment.Source) (*enrichment.TeamLogo, error) {
	var logo enrichment.TeamLogo
	logo.TeamID, logo.Source = teamID, source
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT source_url, content_type, bytes, digest, is_light, fetched_at
		   `+currentCrest+` WHERE c.team_id = $1 AND c.source = $2`,
		teamID.Value, string(source)).
		Scan(&logo.SourceURL, &logo.ContentType, &logo.Bytes, &logo.Digest, &logo.IsLight, &logo.FetchedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &logo, nil
}

// UnmeasuredLogos reads stored crests nothing has measured yet.
func (r *EnrichmentRepository) UnmeasuredLogos(ctx context.Context, limit int) ([]enrichment.TeamLogo, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT team_id, source, content_type, bytes
		   `+currentCrest+` WHERE is_light IS NULL LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []enrichment.TeamLogo
	for rows.Next() {
		var logo enrichment.TeamLogo
		var source string
		if err := rows.Scan(&logo.TeamID.Value, &source, &logo.ContentType, &logo.Bytes); err != nil {
			return nil, err
		}
		logo.Source = enrichment.Source(source)
		out = append(out, logo)
	}
	return out, rows.Err()
}

// SetLogoLightness records a measurement made from bytes already stored.
// checked_at is deliberately untouched: nothing was asked of anybody.
func (r *EnrichmentRepository) SetLogoLightness(ctx context.Context, teamID common.TeamID, source enrichment.Source, light bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE team_logo_cache SET is_light = $3 WHERE team_id = $1 AND source = $2`,
		teamID.Value, string(source), light)
	return err
}

func (r *EnrichmentRepository) LogoMetadata(ctx context.Context, ids []common.TeamID) (map[common.TeamID]map[enrichment.Source]enrichment.TeamLogoMetadata, error) {
	out := map[common.TeamID]map[enrichment.Source]enrichment.TeamLogoMetadata{}
	if len(ids) == 0 {
		return out, nil
	}
	keys := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		keys[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT team_id, source, digest, is_light `+currentCrest+` WHERE c.team_id = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var teamID common.TeamID
		var source enrichment.Source
		var metadata enrichment.TeamLogoMetadata
		if err := rows.Scan(&teamID.Value, &source, &metadata.Digest, &metadata.IsLight); err != nil {
			return nil, err
		}
		if out[teamID] == nil {
			out[teamID] = map[enrichment.Source]enrichment.TeamLogoMetadata{}
		}
		out[teamID][source] = metadata
	}
	return out, rows.Err()
}
