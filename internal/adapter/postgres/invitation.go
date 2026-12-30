package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// InvitationRepository implements chat.ModeratorInvitationRepository
// against moderator_invitation and its permission set.
type InvitationRepository struct {
	pool *pgxpool.Pool
}

func NewInvitationRepository(pool *pgxpool.Pool) *InvitationRepository {
	return &InvitationRepository{pool: pool}
}

func (r *InvitationRepository) CreateInvitation(ctx context.Context, request common.RequestID, inv chat.ModeratorInvitation) (*chat.ModeratorInvitation, bool, error) {
	var saved *chat.ModeratorInvitation
	created := false
	err := RunInTx(ctx, r.pool, func(tx context.Context) error {
		ex := executor(tx, r.pool)
		if err := ensureUser(tx, ex, inv.CreatedBy); err != nil {
			return err
		}
		tag, err := ex.Exec(tx, `INSERT INTO moderator_invitation(token,chat_id,created_by,created_at,expires_at,request_id)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(request_id) DO NOTHING`, inv.Token, inv.ChatID.Value, inv.CreatedBy.Value, inv.CreatedAt, inv.ExpiresAt, request.Value)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var token string
			err := ex.QueryRow(tx, `SELECT token FROM moderator_invitation WHERE request_id=$1 AND chat_id=$2 AND created_by=$3`, request.Value, inv.ChatID.Value, inv.CreatedBy.Value).Scan(&token)
			if errors.Is(err, pgx.ErrNoRows) {
				return chat.ErrAccessDenied
			}
			if err != nil {
				return err
			}
			saved, err = r.Invitation(tx, token)
			return err
		}
		permissions := make([]string, len(inv.Permissions))
		for i, p := range inv.Permissions {
			permissions[i] = string(p)
		}
		_, err = ex.Exec(tx, `INSERT INTO moderator_invitation_permission(token,permission) SELECT $1,unnest($2::text[]) ON CONFLICT DO NOTHING`, inv.Token, permissions)
		saved, created = &inv, true
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return saved, created, nil
}

func (r *InvitationRepository) Invitation(ctx context.Context, token string) (*chat.ModeratorInvitation, error) {
	var inv chat.ModeratorInvitation
	var chatID, createdBy int64
	var permissions []string
	var usedBy *int64
	row := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT token, chat_id, ARRAY(SELECT permission FROM moderator_invitation_permission p WHERE p.token=moderator_invitation.token ORDER BY permission), created_by, created_at, expires_at, used_at, used_by, revoked_at
		   FROM moderator_invitation WHERE token = $1`, token)
	if err := row.Scan(&inv.Token, &chatID, &permissions, &createdBy, &inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &usedBy, &inv.RevokedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	inv.ChatID = common.ChatID{Value: chatID}
	inv.CreatedBy = common.UserID{Value: createdBy}
	inv.Permissions = toPermissions(permissions)
	if usedBy != nil {
		id := common.UserID{Value: *usedBy}
		inv.UsedBy = &id
	}
	return &inv, nil
}

// UseInvitation's WHERE clause is the compare-and-swap that makes accepting
// an invitation exactly-once under concurrent taps: only a row that is still
// unused and unrevoked matches, so a second accept (or a decline racing an
// accept) affects zero rows instead of overwriting the first acceptor.
func (r *InvitationRepository) UseInvitation(ctx context.Context, token string, usedBy common.UserID, usedAt time.Time) (bool, error) {
	// used_by references telegram_user too; the acceptor may be a brand
	// new user who has never interacted with the bot before tapping the
	// invitation link.
	if err := ensureUser(ctx, executor(ctx, r.pool), usedBy); err != nil {
		return false, err
	}
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE moderator_invitation SET used_at = $2, used_by = $3
		  WHERE token = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > $2`,
		token, usedAt, usedBy.Value)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *InvitationRepository) RevokeInvitation(ctx context.Context, group common.ChatID, token string) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE moderator_invitation SET revoked_at=now()
         WHERE token=$1 AND chat_id=$2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at>now()`,
		token, group.Value)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
