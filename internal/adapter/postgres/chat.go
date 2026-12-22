package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

// ChatRepository implements chat.Repository against telegram_chat,
// telegram_user, chat_moderator, and event_topic.
type ChatRepository struct {
	pool *pgxpool.Pool
}

func NewChatRepository(pool *pgxpool.Pool) *ChatRepository {
	return &ChatRepository{pool: pool}
}

func (r *ChatRepository) Find(ctx context.Context, chatID common.ChatID) (*chat.Settings, error) {
	row := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT id, title, locale, timezone, default_topic_id, active, default_top_tier_only, prefer_hltv_flags, stream_language, quiet_from_minute, quiet_to_minute, publish_matches_immediately, result_leaderboard_size, result_plain_text, match_updates_immediate, ai_benchmark_ranked, result_list_visibility, points_mode, exact_tiebreak, quiet_silent, event_table_mode, notification_mode FROM telegram_chat WHERE id = $1`, chatID.Value)
	var s chat.Settings
	var id int64
	if err := row.Scan(&id, &s.Title, &s.Locale, &s.Timezone, &s.DefaultTopicID, &s.Active, &s.DefaultTopTierOnly, &s.PreferHLTVFlags, &s.StreamLanguage, &s.QuietFromMinute, &s.QuietToMinute, &s.PublishMatchesImmediately, &s.ResultLeaderboardSize, &s.ResultPlainText, &s.MatchUpdatesImmediate, &s.AIBenchmarkRanked, &s.ResultListVisibility, &s.PointsMode, &s.ExactTiebreak, &s.QuietSilent, &s.EventTableMode, &s.NotificationMode); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	s.ChatID = common.ChatID{Value: id}
	games, autoSubscribed, err := r.enabledGames(ctx, []int64{id})
	if err != nil {
		return nil, err
	}
	s.EnabledGames, s.AutoSubscribeGames = games[id], autoSubscribed[id]
	return &s, nil
}

func (r *ChatRepository) ListActive(ctx context.Context) ([]chat.Settings, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT id, title, locale, timezone, default_topic_id, active, default_top_tier_only, prefer_hltv_flags, stream_language, quiet_from_minute, quiet_to_minute, publish_matches_immediately, result_leaderboard_size, result_plain_text, match_updates_immediate, ai_benchmark_ranked, result_list_visibility, points_mode, exact_tiebreak, quiet_silent, event_table_mode, notification_mode
		   FROM telegram_chat
		  WHERE active = true
		  ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []chat.Settings
	for rows.Next() {
		var s chat.Settings
		if err := rows.Scan(&s.ChatID.Value, &s.Title, &s.Locale, &s.Timezone, &s.DefaultTopicID, &s.Active, &s.DefaultTopTierOnly, &s.PreferHLTVFlags, &s.StreamLanguage, &s.QuietFromMinute, &s.QuietToMinute, &s.PublishMatchesImmediately, &s.ResultLeaderboardSize, &s.ResultPlainText, &s.MatchUpdatesImmediate, &s.AIBenchmarkRanked, &s.ResultListVisibility, &s.PointsMode, &s.ExactTiebreak, &s.QuietSilent, &s.EventTableMode, &s.NotificationMode); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return r.attachChatGames(ctx, out, rows.Err())
}

func (r *ChatRepository) attachChatGames(ctx context.Context, chats []chat.Settings, readErr error) ([]chat.Settings, error) {
	if readErr != nil {
		return nil, readErr
	}
	ids := make([]int64, len(chats))
	for i := range chats {
		ids[i] = chats[i].ChatID.Value
	}
	games, autoSubscribed, err := r.enabledGames(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		chats[i].EnabledGames = games[id]
		chats[i].AutoSubscribeGames = autoSubscribed[id]
	}
	return chats, nil
}

// enabledGames batch-resolves each chat id's enabled games in one round
// trip — the same batching pattern providerCodes/gameCodes use in
// competition.go, for the same reason: avoids an N+1 query per chat.
func (r *ChatRepository) enabledGames(ctx context.Context, chatIDs []int64) (games, autoSubscribed map[int64][]competition.GameCode, err error) {
	games, autoSubscribed = map[int64][]competition.GameCode{}, map[int64][]competition.GameCode{}
	if len(chatIDs) == 0 {
		return games, autoSubscribed, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT ceg.chat_id, g.code, ceg.auto_subscribe_top_tier
		 FROM chat_enabled_game ceg JOIN game g ON g.id = ceg.game_id WHERE ceg.chat_id = ANY($1)`,
		chatIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var chatID int64
		var code string
		var auto bool
		if err := rows.Scan(&chatID, &code, &auto); err != nil {
			return nil, nil, err
		}
		games[chatID] = append(games[chatID], competition.GameCode(code))
		if auto {
			autoSubscribed[chatID] = append(autoSubscribed[chatID], competition.GameCode(code))
		}
	}
	return games, autoSubscribed, rows.Err()
}

// SetAutoSubscribeGame flips the flag on the chat's row for that game. A
// game the chat doesn't follow has no row to flip, and silently gains
// nothing — enabling it later starts from the default, off.
func (r *ChatRepository) SetAutoSubscribeGame(ctx context.Context, chatID common.ChatID, game competition.GameCode, enabled bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE chat_enabled_game SET auto_subscribe_top_tier = $3
		 WHERE chat_id = $1 AND game_id = (SELECT id FROM game WHERE code = $2)`,
		chatID.Value, string(game), enabled)
	return err
}

// SetEnabledGames replaces the chat's whole set in one transaction — small,
// fixed-cardinality (currently at most len(competition.Games)), so a
// straight delete-then-insert-each needs no batching.
func (r *ChatRepository) SetEnabledGames(ctx context.Context, chatID common.ChatID, games []competition.GameCode) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		if _, err := ex.Exec(ctx, `DELETE FROM chat_enabled_game WHERE chat_id = $1`, chatID.Value); err != nil {
			return err
		}
		for _, g := range games {
			if _, err := ex.Exec(ctx,
				`INSERT INTO chat_enabled_game(chat_id, game_id) SELECT $1, id FROM game WHERE code = $2`,
				chatID.Value, string(g)); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateChatSettings serializes settings changes with updates to dependent tables.
func (r *ChatRepository) UpdateChatSettings(ctx context.Context, id common.ChatID, update func(context.Context) error) error {
	return RunInTx(ctx, r.pool, func(txCtx context.Context) error {
		ex := executor(txCtx, r.pool)
		tag, err := ex.Exec(txCtx, "SELECT id FROM telegram_chat WHERE id=$1 FOR UPDATE", id.Value)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if _, err := ex.Exec(txCtx, "SELECT pg_advisory_xact_lock(hashtextextended('chat-settings:' || $1::bigint::text, 0))", id.Value); err != nil {
				return err
			}
			if _, err := ex.Exec(txCtx, "SELECT id FROM telegram_chat WHERE id=$1 FOR UPDATE", id.Value); err != nil {
				return err
			}
		}
		return update(txCtx)
	})
}

// Save upserts by primary key and preserves the original creation time.
func (r *ChatRepository) Save(ctx context.Context, s chat.Settings) (chat.Settings, error) {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO telegram_chat(id, title, locale, timezone, default_topic_id, active, default_top_tier_only, prefer_hltv_flags, stream_language, quiet_from_minute, quiet_to_minute, publish_matches_immediately, result_leaderboard_size, result_plain_text, match_updates_immediate, ai_benchmark_ranked, result_list_visibility, points_mode, exact_tiebreak, quiet_silent, event_table_mode, notification_mode, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, COALESCE(NULLIF($18, ''), 'current'), $19, $20, $21, $22, now(), now())
		 ON CONFLICT (id) DO UPDATE SET
		   title = excluded.title, locale = excluded.locale, timezone = excluded.timezone,
		   default_topic_id = excluded.default_topic_id, active = excluded.active,
		   default_top_tier_only = excluded.default_top_tier_only,
		   prefer_hltv_flags = excluded.prefer_hltv_flags,
		   stream_language = excluded.stream_language,
		   quiet_from_minute = excluded.quiet_from_minute, quiet_to_minute = excluded.quiet_to_minute,
		   publish_matches_immediately = excluded.publish_matches_immediately,
		   result_leaderboard_size = excluded.result_leaderboard_size, result_plain_text = excluded.result_plain_text, match_updates_immediate = excluded.match_updates_immediate, ai_benchmark_ranked = excluded.ai_benchmark_ranked, result_list_visibility = excluded.result_list_visibility, points_mode = excluded.points_mode,
		   exact_tiebreak = excluded.exact_tiebreak, quiet_silent = excluded.quiet_silent, event_table_mode = excluded.event_table_mode, notification_mode=excluded.notification_mode, updated_at = now()`,
		s.ChatID.Value, s.Title, s.Locale, s.Timezone, s.DefaultTopicID, s.Active, s.DefaultTopTierOnly,
		s.PreferHLTVFlags, s.StreamLanguage, s.QuietFromMinute, s.QuietToMinute, s.PublishMatchesImmediately, s.ResultLeaderboardSize, s.ResultPlainText, s.MatchUpdatesImmediate, s.AIBenchmarkRanked, s.ResultListVisibility, s.PointsMode, s.ExactTiebreak, s.QuietSilent, s.EventTableMode, s.NotificationMode)
	return s, err
}

// MigrateChatID renames a chat's primary key everywhere at once via the ON
// UPDATE CASCADE foreign keys added in migration 0025. If newID already has
// its own row — a race where the bot was somehow contacted under the new
// id before the migration service message arrived — that row is already
// the source of truth, so oldID's (now-orphaned) row is deleted instead of
// overwriting it.
func (r *ChatRepository) MigrateChatID(ctx context.Context, oldID, newID common.ChatID) error {
	if oldID == newID {
		return nil
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		var newExists bool
		if err := ex.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM telegram_chat WHERE id = $1)`, newID.Value).Scan(&newExists); err != nil {
			return err
		}
		if newExists {
			_, err := ex.Exec(ctx, `DELETE FROM telegram_chat WHERE id = $1`, oldID.Value)
			return err
		}
		if _, err := ex.Exec(ctx, `UPDATE message_widget SET target_chat_id=$2 WHERE source_chat_id=$1 AND target_chat_id=$1`, oldID.Value, newID.Value); err != nil {
			return err
		}
		_, err := ex.Exec(ctx, `UPDATE telegram_chat SET id = $2 WHERE id = $1`, oldID.Value, newID.Value)
		return err
	})
}

func (r *ChatRepository) IsModerator(ctx context.Context, chatID common.ChatID, userID common.UserID) (bool, error) {
	var exists bool
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM chat_moderator WHERE chat_id = $1 AND user_id = $2)`,
		chatID.Value, userID.Value).Scan(&exists)
	return exists, err
}

// ensureUser auto-creates a stub telegram_user row if missing, with a
// placeholder display name ("Telegram user <id>"), so any foreign key
// referencing telegram_user resolves regardless of which repository writes
// first — chat_moderator (via ChatRepository) and moderator_invitation (via
// InvitationRepository.created_by) both depend on this.
func (r *ChatRepository) ensureUser(ctx context.Context, id common.UserID) error {
	return ensureUser(ctx, executor(ctx, r.pool), id)
}

func ensureUser(ctx context.Context, ex dbtx, id common.UserID) error {
	_, err := ex.Exec(ctx,
		`INSERT INTO telegram_user(id, display_name) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`,
		id.Value, "Telegram user "+id.String())
	return err
}

func (r *ChatRepository) AddModerator(ctx context.Context, m chat.Moderator) error {
	if err := r.ensureUser(ctx, m.UserID); err != nil {
		return err
	}
	if err := r.ensureUser(ctx, m.AppointedBy); err != nil {
		return err
	}
	if m.DisplayName != "" || m.Username != "" {
		_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE telegram_user SET display_name = CASE WHEN $2 <> '' THEN $2 ELSE display_name END, username = NULLIF($3, ''), updated_at = now() WHERE id = $1`, m.UserID.Value, m.DisplayName, m.Username)
		if err != nil {
			return err
		}
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO chat_moderator(chat_id, user_id, appointed_by, appointed_at) VALUES ($1, $2, $3, now())
		 ON CONFLICT (chat_id, user_id) DO UPDATE SET appointed_by = excluded.appointed_by, appointed_at = now()`,
		m.ChatID.Value, m.UserID.Value, m.AppointedBy.Value)
	if err != nil {
		return err
	}
	return r.SetModeratorPermissions(ctx, m.ChatID, m.UserID, m.Permissions)
}

func (r *ChatRepository) RemoveModerator(ctx context.Context, chatID common.ChatID, userID common.UserID) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`DELETE FROM chat_moderator WHERE chat_id = $1 AND user_id = $2`, chatID.Value, userID.Value)
	return err
}

// toPermissions converts the raw permission slugs Postgres returns into
// domain values, silently dropping anything that isn't currently a known
// permission (a slug from a since-removed permission, say) rather than
// failing the whole read.
func toPermissions(raw []string) []chat.Permission {
	var out []chat.Permission
	for _, s := range raw {
		p := chat.Permission(s)
		if chat.ValidPermission(p) {
			out = append(out, p)
		}
	}
	return out
}

func (r *ChatRepository) ModeratorPermissions(ctx context.Context, chatID common.ChatID, userID common.UserID) ([]chat.Permission, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT permission FROM chat_moderator_permission WHERE chat_id = $1 AND user_id = $2`,
		chatID.Value, userID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var raw []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		raw = append(raw, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return toPermissions(raw), nil
}

// SetModeratorPermissions replaces the full permission set inside one
// transaction — delete-then-insert rather than a diff, since the set is
// always small (at most four permissions) and the wizard always submits the
// complete target set anyway.
func (r *ChatRepository) SetModeratorPermissions(ctx context.Context, chatID common.ChatID, userID common.UserID, permissions []chat.Permission) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		if _, err := executor(ctx, r.pool).Exec(ctx,
			`DELETE FROM chat_moderator_permission WHERE chat_id = $1 AND user_id = $2`,
			chatID.Value, userID.Value); err != nil {
			return err
		}
		for _, p := range permissions {
			if _, err := executor(ctx, r.pool).Exec(ctx,
				`INSERT INTO chat_moderator_permission(chat_id, user_id, permission) VALUES ($1, $2, $3)
				 ON CONFLICT DO NOTHING`,
				chatID.Value, userID.Value, string(p)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *ChatRepository) UserProfile(ctx context.Context, userID common.UserID) (*chat.UserProfile, error) {
	var profile chat.UserProfile
	var username, displayName string
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT COALESCE(username, ''), display_name FROM telegram_user WHERE id = $1`, userID.Value).
		Scan(&username, &displayName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	profile.UserID = userID
	profile.Username = username
	profile.DisplayName = displayName
	return &profile, nil
}

func (r *ChatRepository) UserProfiles(ctx context.Context, userIDs []common.UserID) (map[common.UserID]chat.UserProfile, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	values := make([]int64, len(userIDs))
	for i, id := range userIDs {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT id, COALESCE(username, ''), display_name FROM telegram_user WHERE id = ANY($1)`, values)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[common.UserID]chat.UserProfile, len(userIDs))
	for rows.Next() {
		var id int64
		var profile chat.UserProfile
		if err := rows.Scan(&id, &profile.Username, &profile.DisplayName); err != nil {
			return nil, err
		}
		profile.UserID = common.UserID{Value: id}
		out[profile.UserID] = profile
	}
	return out, rows.Err()
}

func (r *ChatRepository) EventTopic(ctx context.Context, chatID common.ChatID, eventID common.EventID) (*int64, error) {
	var topicID int64
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT topic_id FROM event_topic WHERE chat_id = $1 AND event_id = $2`, chatID.Value, eventID.Value).Scan(&topicID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &topicID, nil
}

func (r *ChatRepository) SaveEventTopic(ctx context.Context, t chat.EventTopic) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO event_topic(chat_id, event_id, topic_id) VALUES ($1, $2, $3)
		 ON CONFLICT (chat_id, event_id) DO UPDATE SET topic_id = excluded.topic_id`,
		t.ChatID.Value, t.EventID.Value, t.TopicID)
	return err
}

func (r *ChatRepository) ClearEventTopic(ctx context.Context, chatID common.ChatID, eventID common.EventID) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`DELETE FROM event_topic WHERE chat_id = $1 AND event_id = $2`, chatID.Value, eventID.Value)
	return err
}

var (
	_ chat.Repository       = (*ChatRepository)(nil)
	_ chat.ActiveChatLister = (*ChatRepository)(nil)
)

// Nickname and SetNickname persist a user's own chosen result-list name —
// see chat.Repository's doc comment for why it is a separate column from
// display_name rather than an override flag on it.
func (r *ChatRepository) Nickname(ctx context.Context, userID common.UserID) (*string, error) {
	var nickname *string
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT nickname FROM telegram_user WHERE id = $1`, userID.Value).Scan(&nickname)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return nickname, err
}

func (r *ChatRepository) SetNickname(ctx context.Context, userID common.UserID, nickname string) error {
	if err := r.ensureUser(ctx, userID); err != nil {
		return err
	}
	var value *string
	if nickname != "" {
		value = &nickname
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE telegram_user SET nickname = $2, updated_at = now() WHERE id = $1`, userID.Value, value)
	return err
}

func (r *ChatRepository) UserLocale(ctx context.Context, userID common.UserID) (*common.LocaleCode, error) {
	var raw *string
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT locale FROM telegram_user WHERE id = $1`, userID.Value).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, nil
	}
	locale := common.LocaleFrom(*raw)
	return &locale, nil
}

// UserTimezone and SetUserTimezone persist the person's own zone for
// private-chat screens — NULL means they never chose one.
func (r *ChatRepository) UserTimezone(ctx context.Context, userID common.UserID) (*string, error) {
	var zone *string
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT timezone FROM telegram_user WHERE id = $1`, userID.Value).Scan(&zone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return zone, err
}

func (r *ChatRepository) SetUserTimezone(ctx context.Context, userID common.UserID, timezone string) error {
	if err := r.ensureUser(ctx, userID); err != nil {
		return err
	}
	var value *string
	if timezone != "" {
		value = &timezone
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE telegram_user SET timezone = $2, updated_at = now() WHERE id = $1`, userID.Value, value)
	return err
}

func (r *ChatRepository) SetDMReachable(ctx context.Context, userID common.UserID, reachable bool) error {
	const upsert = `
		INSERT INTO telegram_user(id, display_name, dm_reachable, dm_unavailable_since)
		VALUES ($1, $2, $3, CASE WHEN $3 THEN NULL ELSE now() END)
		ON CONFLICT (id) DO UPDATE SET dm_reachable=EXCLUDED.dm_reachable,
			dm_unavailable_since=EXCLUDED.dm_unavailable_since, updated_at=now()`
	query := upsert
	if !reachable && userID.Value > 0 {
		query = `WITH blocked AS (` + upsert + ` RETURNING id)
			UPDATE outbox_event o SET discarded_at=now()
			FROM blocked WHERE ` + pendingTelegramDelivery + ` AND ` + outboxDestination + `=blocked.id::text`
	}
	_, err := executor(ctx, r.pool).Exec(ctx, query, userID.Value, "Telegram user "+userID.String(), reachable)
	return err
}

func (r *ChatRepository) FilterDMReachable(ctx context.Context, userIDs []common.UserID) ([]common.UserID, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	values := make([]int64, len(userIDs))
	for i, id := range userIDs {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT id FROM telegram_user WHERE id = ANY($1) AND dm_reachable`, values)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.UserID
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, common.UserID{Value: id})
	}
	return out, rows.Err()
}

var _ common.NotificationAudience = (*ChatRepository)(nil)

// Recipients narrows candidates to those who opted into kind AND can be
// reached by DM. Both conditions matter: an opt-in from someone who has
// since blocked the bot would otherwise produce a failing send per match.
func (r *ChatRepository) Recipients(ctx context.Context, kind common.NotificationKind, candidates []common.UserID) ([]common.UserID, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	if !common.KnownNotificationKind(kind) {
		return nil, fmt.Errorf("unknown notification kind %q", kind)
	}
	values := make([]int64, len(candidates))
	for i, id := range candidates {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT u.id FROM telegram_user u
		   JOIN notification_preference p
		     ON p.scope = 'user' AND p.subject_id = u.id AND p.kind = $2 AND p.enabled
		  WHERE u.id = ANY($1) AND u.dm_reachable`, values, string(kind))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.UserID
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, common.UserID{Value: id})
	}
	return out, rows.Err()
}

var _ common.NotifySwitchboard = (*ChatRepository)(nil)

// NotifyEnabled respects explicit choices before applying chat defaults.
func (r *ChatRepository) NotifyEnabled(ctx context.Context, scope common.NotifyScope, subject int64, kind string) (bool, error) {
	if scope == common.ScopeChat && kind == string(common.ChatPollMedia) {
		mode, err := r.PollMediaMode(ctx, common.ChatID{Value: subject})
		return err == nil && mode != "NONE", err
	}
	var on bool
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT enabled FROM notification_preference WHERE scope = $1 AND subject_id = $2 AND kind = $3`,
		string(scope), subject, kind).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return scope == common.ScopeChat && common.ChatNotificationEnabled(nil, common.ChatNotificationKind(kind)), nil
	}
	return on, err
}

// NotifySettings returns every switch this subject has a row for, for the
// settings screen to render in one read.
func (r *ChatRepository) NotifySettings(ctx context.Context, scope common.NotifyScope, subject int64) (map[string]bool, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT kind, enabled FROM notification_preference WHERE scope = $1 AND subject_id = $2
 UNION ALL SELECT 'poll_media',mode<>'NONE' FROM chat_poll_media WHERE $1='chat' AND chat_id=$2`,
		string(scope), subject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var kind string
		var on bool
		if err := rows.Scan(&kind, &on); err != nil {
			return nil, err
		}
		out[kind] = on
	}
	return out, rows.Err()
}

// SetNotifyEnabled writes one switch. The row carries its own subject, so
// nothing has to exist in telegram_chat or telegram_user first — an
// operator chat id from configuration never will.
func (r *ChatRepository) SetNotifyEnabled(ctx context.Context, scope common.NotifyScope, subject int64, kind string, on bool) error {
	if scope == common.ScopeChat && kind == string(common.ChatPollMedia) {
		mode := "NONE"
		if on {
			mode = "PHOTO"
			motion, err := r.NotifyEnabled(ctx, scope, subject, string(common.ChatWidgetMotion))
			if err != nil {
				return err
			}
			if motion {
				mode = "ANIMATION"
			}
		}
		return r.SetPollMediaMode(ctx, common.ChatID{Value: subject}, mode)
	}

	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO notification_preference (scope, subject_id, kind, enabled) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (scope, subject_id, kind)
		 DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now()`,
		string(scope), subject, kind, on)
	return err
}

// NotifySubjects asks the fan-out question once for a whole batch.
func (r *ChatRepository) NotifySubjects(ctx context.Context, scope common.NotifyScope, kind string, candidates []int64) ([]int64, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	query := `SELECT subject_id FROM notification_preference
		  WHERE scope = $1 AND kind = $2 AND enabled AND subject_id = ANY($3)`
	if scope == common.ScopeChat && common.ChatNotificationEnabled(nil, common.ChatNotificationKind(kind)) {
		query = `SELECT c.id FROM telegram_chat c
    LEFT JOIN notification_preference p ON p.scope=$1 AND p.subject_id=c.id AND p.kind=$2
    LEFT JOIN chat_poll_media m ON m.chat_id=c.id
    WHERE c.id=ANY($3) AND CASE WHEN $2='poll_media' THEN COALESCE(m.mode,'PHOTO')<>'NONE' ELSE COALESCE(p.enabled,true) END`
	}
	rows, err := executor(ctx, r.pool).Query(ctx, query, string(scope), kind, candidates)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *ChatRepository) SetUserLocale(ctx context.Context, userID common.UserID, locale common.LocaleCode) error {
	if err := r.ensureUser(ctx, userID); err != nil {
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE telegram_user SET locale = $2, updated_at = now() WHERE id = $1`, userID.Value, string(locale))
	return err
}

// RecordManaged best-effort-indexes that userID has just passed a
// manager/admin check for chatID — powers ManagedChats. ensureUser first
// since chat_manager_seen FKs to telegram_user, and a Telegram owner/admin
// who has never been added as a moderator may not have a user row yet.
func (r *ChatRepository) RecordManaged(ctx context.Context, chatID common.ChatID, userID common.UserID) error {
	if err := r.ensureUser(ctx, userID); err != nil {
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO chat_manager_seen(chat_id, user_id, last_confirmed_at) VALUES ($1, $2, now())
		 ON CONFLICT (chat_id, user_id) DO UPDATE SET last_confirmed_at = now()`,
		chatID.Value, userID.Value)
	return err
}

const managedChatSelection = `
		  FROM chat_manager_seen s
		  JOIN telegram_chat c ON c.id = s.chat_id
		 WHERE s.user_id = $1 AND c.active = true`

const managedChatOrder = ` ORDER BY s.last_confirmed_at DESC`

func (r *ChatRepository) HasManagedChat(ctx context.Context, userID common.UserID) (bool, error) {
	var exists bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS (SELECT 1`+managedChatSelection+`)`, userID.Value).Scan(&exists)
	return exists, err
}

func (r *ChatRepository) ManagedChatSummaries(ctx context.Context, userID common.UserID) ([]chat.ManagedChatSummary, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT c.id, c.title`+managedChatSelection+managedChatOrder, userID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var summaries []chat.ManagedChatSummary
	for rows.Next() {
		var summary chat.ManagedChatSummary
		if err := rows.Scan(&summary.ChatID.Value, &summary.Title); err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}

func (r *ChatRepository) ManagedChats(ctx context.Context, userID common.UserID) ([]chat.Settings, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT c.id, c.title, c.locale, c.timezone, c.default_topic_id, c.active, c.default_top_tier_only, c.prefer_hltv_flags, c.stream_language, c.quiet_from_minute, c.quiet_to_minute, publish_matches_immediately, result_leaderboard_size, result_plain_text, match_updates_immediate, ai_benchmark_ranked, result_list_visibility, points_mode, exact_tiebreak, quiet_silent, event_table_mode, notification_mode`+managedChatSelection+managedChatOrder, userID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []chat.Settings
	for rows.Next() {
		var s chat.Settings
		if err := rows.Scan(&s.ChatID.Value, &s.Title, &s.Locale, &s.Timezone, &s.DefaultTopicID, &s.Active, &s.DefaultTopTierOnly, &s.PreferHLTVFlags, &s.StreamLanguage, &s.QuietFromMinute, &s.QuietToMinute, &s.PublishMatchesImmediately, &s.ResultLeaderboardSize, &s.ResultPlainText, &s.MatchUpdatesImmediate, &s.AIBenchmarkRanked, &s.ResultListVisibility, &s.PointsMode, &s.ExactTiebreak, &s.QuietSilent, &s.EventTableMode, &s.NotificationMode); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return r.attachChatGames(ctx, out, rows.Err())
}

func (r *ChatRepository) SetDMSession(ctx context.Context, userID common.UserID, chatID common.ChatID) error {
	if err := r.ensureUser(ctx, userID); err != nil {
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO dm_admin_session(user_id, chat_id, updated_at) VALUES ($1, $2, now())
		 ON CONFLICT (user_id) DO UPDATE SET chat_id = excluded.chat_id, updated_at = now()`,
		userID.Value, chatID.Value)
	return err
}

func (r *ChatRepository) DMSession(ctx context.Context, userID common.UserID) (*common.ChatID, error) {
	var chatID int64
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT chat_id FROM dm_admin_session WHERE user_id = $1`, userID.Value).Scan(&chatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &common.ChatID{Value: chatID}, nil
}

func (r *ChatRepository) ClearDMSession(ctx context.Context, userID common.UserID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM dm_admin_session WHERE user_id = $1`, userID.Value)
	return err
}

func (r *ChatRepository) ListModerators(ctx context.Context, chatID common.ChatID) ([]chat.ModeratorInfo, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT m.user_id, COALESCE(u.username, ''), u.display_name, m.appointed_by,
		       COALESCE(array_agg(p.permission) FILTER (WHERE p.permission IS NOT NULL), '{}')
		  FROM chat_moderator m
		  JOIN telegram_user u ON u.id = m.user_id
		  LEFT JOIN chat_moderator_permission p ON p.chat_id = m.chat_id AND p.user_id = m.user_id
		 WHERE m.chat_id = $1
		 GROUP BY m.user_id, u.username, u.display_name, m.appointed_by
		 ORDER BY lower(u.display_name), m.user_id`, chatID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []chat.ModeratorInfo
	for rows.Next() {
		var item chat.ModeratorInfo
		var uid, appointed int64
		var perms []string
		if err := rows.Scan(&uid, &item.Username, &item.DisplayName, &appointed, &perms); err != nil {
			return nil, err
		}
		item.UserID = common.UserID{Value: uid}
		item.AppointedBy = common.UserID{Value: appointed}
		item.Permissions = toPermissions(perms)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *ChatRepository) DMUnavailable(ctx context.Context, user common.UserID) (bool, error) {
	var blocked bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM telegram_user WHERE id=$1 AND dm_unavailable_since IS NOT NULL)`, user.Value).Scan(&blocked)
	return blocked, err
}
