package chat

import (
	"context"
	"errors"

	"cybersport-predictor/internal/platform/common"
)

// ErrAccessDenied is returned by AuthorizationService when the caller
// isn't allowed to manage the chat.
var ErrAccessDenied = errors.New("user is not allowed to manage this chat")

type MemberRole string

const (
	RoleOwner         MemberRole = "OWNER"
	RoleAdministrator MemberRole = "ADMINISTRATOR"
	RoleMember        MemberRole = "MEMBER"
	RoleRestricted    MemberRole = "RESTRICTED"
	RoleLeft          MemberRole = "LEFT"
	RoleKicked        MemberRole = "KICKED"
)

// MembershipGateway fetches a user's live Telegram role for a chat.
type MembershipGateway interface {
	Role(ctx context.Context, chatID common.ChatID, userID common.UserID) (MemberRole, error)
}

type AdministratorLister interface {
	Administrators(ctx context.Context, chatID common.ChatID) ([]common.UserID, error)
}

// AuthorizationService implements the exact canManage rule: Telegram
// owner/admin always passes; a MEMBER passes only if also flagged as an
// internal moderator (moderator flag alone is insufficient without current
// Telegram membership — RESTRICTED/LEFT/KICKED never pass even if flagged).
type AuthorizationService struct {
	chats    Repository
	telegram MembershipGateway
}

func NewAuthorizationService(chats Repository, telegram MembershipGateway) *AuthorizationService {
	return &AuthorizationService{chats: chats, telegram: telegram}
}

func (s *AuthorizationService) IsTelegramAdmin(ctx context.Context, chatID common.ChatID, userID common.UserID) (bool, error) {
	role, err := s.liveRole(ctx, chatID, userID)
	if err != nil {
		return false, err
	}
	return role == RoleOwner || role == RoleAdministrator, nil
}

func (s *AuthorizationService) CanManage(ctx context.Context, chatID common.ChatID, userID common.UserID) (bool, error) {
	role, err := s.liveRole(ctx, chatID, userID)
	if err != nil {
		return false, err
	}
	if role == RoleOwner || role == RoleAdministrator {
		return true, nil
	}
	if role == RoleMember {
		return s.chats.IsModerator(ctx, chatID, userID)
	}
	return false, nil
}

// HasOtherManager reports whether OtherManagers would return anything,
// without paying for building the full deduplicated list — cheaper for
// callers (e.g. picking which explanation text to show) that only need the
// yes/no answer.
func (s *AuthorizationService) HasOtherManager(ctx context.Context, chatID common.ChatID, actor common.UserID) (bool, error) {
	if admins, ok := s.telegram.(AdministratorLister); ok {
		ids, err := admins.Administrators(ctx, chatID)
		if err != nil {
			return false, err
		}
		for _, id := range ids {
			if id != actor {
				return true, nil
			}
		}
	}
	items, err := s.chats.ListModerators(ctx, chatID)
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if item.UserID == actor {
			continue
		}
		ok, err := s.CanManage(ctx, chatID, item.UserID)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// OtherManagers returns the other active administrators and moderators.
func (s *AuthorizationService) OtherManagers(ctx context.Context, chatID common.ChatID, actor common.UserID) ([]common.UserID, error) {
	return s.otherManagers(ctx, chatID, actor, s.CanManage)
}

// OtherApprovers limits requests to people who can decide this action.
func (s *AuthorizationService) OtherApprovers(ctx context.Context, chatID common.ChatID, actor common.UserID, kind ApprovalKind) ([]common.UserID, error) {
	permission := kind.Permission()
	if !ValidPermission(permission) {
		return nil, ErrAccessDenied
	}
	return s.otherManagers(ctx, chatID, actor, func(ctx context.Context, id common.ChatID, user common.UserID) (bool, error) {
		return s.HasPermission(ctx, id, user, permission)
	})
}

func (s *AuthorizationService) otherManagers(ctx context.Context, chatID common.ChatID, actor common.UserID, eligible func(context.Context, common.ChatID, common.UserID) (bool, error)) ([]common.UserID, error) {
	seen := map[common.UserID]bool{actor: true}
	var out []common.UserID
	add := func(id common.UserID) {
		if seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}

	if admins, ok := s.telegram.(AdministratorLister); ok {
		ids, err := admins.Administrators(ctx, chatID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			add(id)
		}
	}
	items, err := s.chats.ListModerators(ctx, chatID)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if seen[item.UserID] {
			continue
		}
		ok, err := eligible(ctx, chatID, item.UserID)
		if err != nil {
			return nil, err
		}
		if ok {
			add(item.UserID)
		}
	}
	return out, nil
}

func (s *AuthorizationService) RequireManager(ctx context.Context, chatID common.ChatID, userID common.UserID) error {
	ok, err := s.CanManage(ctx, chatID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAccessDenied
	}
	return nil
}

func (s *AuthorizationService) RequireTelegramAdmin(ctx context.Context, chatID common.ChatID, userID common.UserID) error {
	ok, err := s.IsTelegramAdmin(ctx, chatID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAccessDenied
	}
	return nil
}

type PermissionDecision struct {
	Allowed       bool
	TelegramAdmin bool
}

// CheckPermission returns both capabilities from the same live membership read.
func (s *AuthorizationService) CheckPermission(ctx context.Context, chatID common.ChatID, userID common.UserID, permission Permission) (PermissionDecision, error) {
	role, err := s.liveRole(ctx, chatID, userID)
	if err != nil {
		return PermissionDecision{}, err
	}
	switch role {
	case RoleOwner, RoleAdministrator:
		return PermissionDecision{Allowed: true, TelegramAdmin: true}, nil
	case RoleMember:
		perms, err := s.chats.ModeratorPermissions(ctx, chatID, userID)
		if err != nil {
			return PermissionDecision{}, err
		}
		return PermissionDecision{Allowed: HasPermission(perms, permission)}, nil
	default:
		return PermissionDecision{}, nil
	}
}

func (s *AuthorizationService) HasPermission(ctx context.Context, chatID common.ChatID, userID common.UserID, permission Permission) (bool, error) {
	decision, err := s.CheckPermission(ctx, chatID, userID, permission)
	return decision.Allowed, err
}

// RequirePermission is HasPermission's error-returning form, mirroring
// RequireManager.
func (s *AuthorizationService) RequirePermission(ctx context.Context, chatID common.ChatID, userID common.UserID, permission Permission) error {
	ok, err := s.HasPermission(ctx, chatID, userID, permission)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAccessDenied
	}
	return nil
}

// IsMember reports whether userID currently belongs to chatID at all
// (any role except LEFT/KICKED) — the membership check the moderator
// invitation flow runs before granting access, independent of whether the
// user is already trusted with anything.
func (s *AuthorizationService) IsMember(ctx context.Context, chatID common.ChatID, userID common.UserID) (bool, error) {
	role, err := s.displayRole(ctx, chatID, userID)
	return err == nil && role.isMember(), err
}

func (s *AuthorizationService) liveRole(ctx context.Context, id common.ChatID, user common.UserID) (MemberRole, error) {
	role, err := s.telegram.Role(ctx, id, user)
	if view := s.menuMembership(ctx, user); view != nil {
		if err != nil {
			view.roles.Delete(id)
		} else {
			view.roles.Store(id, role)
		}
	}
	return role, err
}

func (s *AuthorizationService) displayRole(ctx context.Context, id common.ChatID, user common.UserID) (MemberRole, error) {
	if view := s.menuMembership(ctx, user); view != nil {
		if role, ok := view.roles.Load(id); ok {
			return role.(MemberRole), nil
		}
	}
	return s.liveRole(ctx, id, user)
}

// MenuPermissions controls presentation only. Action guards always use liveRole.
func (s *AuthorizationService) MenuPermissions(ctx context.Context, id common.ChatID, user common.UserID) ([]Permission, bool, error) {
	role, err := s.displayRole(ctx, id, user)
	if err != nil {
		return nil, false, err
	}
	switch role {
	case RoleOwner, RoleAdministrator:
		return AllPermissions(), true, nil
	case RoleMember:
		grants, err := s.chats.ModeratorPermissions(ctx, id, user)
		return grants, false, err
	default:
		return nil, false, nil
	}
}
