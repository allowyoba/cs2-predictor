package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

var _ enrichment.TeamEmojiStore = (*EnrichmentRepository)(nil)

// PendingEmoji picks one cached crest per team — the provider's, else HLTV's
// — and keeps those with no emoji or an emoji drawn from a different crest.
func (r *EnrichmentRepository) PendingEmoji(ctx context.Context, limit int) ([]enrichment.TeamEmojiNeed, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT p.team_id, p.source, p.digest, p.content_type, p.bytes, p.country
		  FROM (
		        SELECT DISTINCT ON (c.team_id)
		               c.team_id, c.source, c.digest, c.content_type, c.bytes,
		               COALESCE(NULLIF(t.location, ''), NULLIF(t.hltv_location, ''), '') AS country,
		               t.updated_at
		          `+currentCrest+`
		         ORDER BY c.team_id, (c.source = 'PANDASCORE') DESC
		       ) p
		  LEFT JOIN team_emoji e ON e.team_id = p.team_id
		 WHERE e.team_id IS NULL OR e.source <> p.source OR e.logo_digest <> p.digest
		 ORDER BY p.updated_at DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []enrichment.TeamEmojiNeed
	for rows.Next() {
		var need enrichment.TeamEmojiNeed
		var source string
		if err := rows.Scan(&need.TeamID.Value, &source, &need.LogoDigest, &need.ContentType, &need.Bytes, &need.Country); err != nil {
			return nil, err
		}
		need.Source = enrichment.Source(source)
		out = append(out, need)
	}
	return out, rows.Err()
}

func (r *EnrichmentRepository) SaveEmoji(ctx context.Context, e enrichment.TeamEmoji) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		INSERT INTO team_emoji(team_id, source, logo_digest, sticker_set, custom_emoji_id)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (team_id) DO UPDATE
		   SET source = excluded.source, logo_digest = excluded.logo_digest,
		       sticker_set = excluded.sticker_set, custom_emoji_id = excluded.custom_emoji_id,
		       created_at = now()`,
		e.TeamID.Value, string(e.Source), e.LogoDigest, e.StickerSet, e.CustomEmojiID)
	return err
}

// LatestSet is the set with the highest name among those in use. Names are
// numbered, and the numbered part is zero-padded, so name order is age order.
func (r *EnrichmentRepository) LatestSet(ctx context.Context) (string, int, error) {
	var name string
	var size int
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT sticker_set, count(*) FROM team_emoji
		 WHERE sticker_set <> ''
		 GROUP BY sticker_set ORDER BY sticker_set DESC LIMIT 1`).Scan(&name, &size)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	return name, size, err
}

func (r *EnrichmentRepository) EmojiIDs(ctx context.Context) (map[common.TeamID]string, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT e.team_id, e.custom_emoji_id `+currentCrest+`
 JOIN team_emoji e ON e.team_id=c.team_id AND e.source=c.source AND e.logo_digest=c.digest
 WHERE e.custom_emoji_id <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[common.TeamID]string{}
	for rows.Next() {
		var id common.TeamID
		var emoji string
		if err := rows.Scan(&id.Value, &emoji); err != nil {
			return nil, err
		}
		out[id] = emoji
	}
	return out, rows.Err()
}
