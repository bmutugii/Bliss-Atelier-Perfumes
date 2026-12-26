package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Service errors.
var (
	ErrSessionNotFound           = errors.New("session not found or revoked")
	ErrSessionExpired            = errors.New("session has expired")
	ErrAccountDeactivated        = errors.New("account is deactivated")
	ErrInvalidRole               = errors.New("invalid role")
	ErrCannotDeactivateSoleOwner = errors.New("cannot deactivate the sole owner of the store")
	ErrCannotDemoteSoleOwner     = errors.New("cannot demote the sole owner of the store")
	ErrInvalidCSRF               = errors.New("invalid or expired csrf token")
	ErrPermissionDenied          = errors.New("permission denied: insufficient authority")
	ErrBootstrapNotAllowed       = errors.New("initial owner bootstrap is already completed or target account not found")
	ErrInvalidDisplayName        = errors.New("display name must be between 1 and 120 characters")
)

// Service coordinates authentication, session state, anti-CSRF, and RBAC authorization.
type Service struct {
	store               Store
	verifier            OIDCVerifier
	bootstrapOwnerEmail string
}

func NewService(store Store, verifier OIDCVerifier) *Service {
	return &Service{
		store:    store,
		verifier: verifier,
	}
}

// SetBootstrapOwnerEmail configures the email that is eligible for one-time initial owner bootstrap.
func (s *Service) SetBootstrapOwnerEmail(email string) {
	s.bootstrapOwnerEmail = strings.TrimSpace(email)
}

// IsSafeReturnURL ensures return URLs are relative paths preventing open redirect vulnerabilities.
func IsSafeReturnURL(target string) bool {
	if target == "" {
		return true
	}
	// Must start with '/' and not '//' (which browsers treat as protocol-relative external URLs)
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return false
	}
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	return u.Host == "" && u.Scheme == ""
}

// BeginLogin creates a browser-bound login transaction and returns the Google authorization URL.
func (s *Service) BeginLogin(ctx context.Context, returnURL string, ip string, userAgent string) (authURL string, bindingCookie string, err error) {
	if !IsSafeReturnURL(returnURL) {
		returnURL = "/"
	}

	state, err := RandomString(32)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate state: %w", err)
	}
	nonce, err := RandomString(32)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate nonce: %w", err)
	}
	pkceVerifier, err := GeneratePKCEVerifier()
	if err != nil {
		return "", "", fmt.Errorf("failed to generate pkce verifier: %w", err)
	}
	bindingCookie, err = RandomString(32)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate binding cookie: %w", err)
	}

	stateHash := HashToken(state)
	browserBindingHash := BrowserBindingHash(bindingCookie, userAgent)
	codeChallenge := ComputePKCEChallenge(pkceVerifier)

	ltx := LoginTransaction{
		StateHash:          stateHash,
		Nonce:              nonce,
		PKCEVerifier:       pkceVerifier,
		BrowserBindingHash: browserBindingHash,
		ReturnURL:          returnURL,
		ExpiresAt:          time.Now().Add(LoginTransactionExpiry),
	}

	if err := s.store.CreateLoginTransaction(ctx, ltx); err != nil {
		return "", "", fmt.Errorf("failed to persist login transaction: %w", err)
	}

	authURL = s.verifier.AuthCodeURL(state, nonce, codeChallenge)
	return authURL, bindingCookie, nil
}

// CompleteLogin validates OIDC callback params, exchanges code with PKCE, verifies token,
// resolves/provisions user, and creates an authoritative session. Returns user, session, rawToken, csrfToken, returnURL, error.
func (s *Service) CompleteLogin(ctx context.Context, state string, code string, bindingCookie string, ip string, userAgent string) (*User, *UserSession, string, string, string, error) {
	if state == "" || code == "" || bindingCookie == "" {
		return nil, nil, "", "", "", errors.New("missing oauth state, code, or browser binding")
	}

	stateHash := HashToken(state)
	browserBindingHash := BrowserBindingHash(bindingCookie, userAgent)

	// 1. Consume login transaction (atomic, single-use, browser-bound)
	tx, err := s.store.ConsumeLoginTransaction(ctx, stateHash, browserBindingHash)
	if err != nil {
		return nil, nil, "", "", "", fmt.Errorf("invalid oauth transaction: %w", err)
	}

	// 2. Exchange authorization code with PKCE verifier
	rawIDToken, err := s.verifier.ExchangeCode(ctx, code, tx.PKCEVerifier)
	if err != nil {
		return nil, nil, "", "", "", fmt.Errorf("token exchange failed: %w", err)
	}

	// 3. Cryptographically verify ID token and nonce
	profile, err := s.verifier.VerifyIDToken(ctx, rawIDToken, tx.Nonce)
	if err != nil {
		return nil, nil, "", "", "", fmt.Errorf("id token verification failed: %w", err)
	}

	// 4. Resolve or create user account (google_sub is primary identity key)
	// Security: Only associate and trust email if Google has cryptographically verified it.
	// This prevents unverified email claims from hijacking accounts or satisfying bootstrap requirements.
	userEmail := ""
	if profile.EmailVerified {
		userEmail = strings.TrimSpace(profile.Email)
	}
	user, err := s.store.UpsertUserByGoogleSub(ctx, profile.Subject, userEmail, profile.Name, profile.Picture)
	if err != nil {
		return nil, nil, "", "", "", fmt.Errorf("failed to upsert user account: %w", err)
	}

	// If bootstrap owner email is configured, and user's verified email matches, bootstrap if no owner exists
	if s.bootstrapOwnerEmail != "" && user.Role != RoleOwner && strings.EqualFold(userEmail, s.bootstrapOwnerEmail) {
		if _, bErr := s.BootstrapInitialOwner(ctx, userEmail); bErr == nil {
			if updatedUser, uErr := s.store.GetUserByID(ctx, user.ID); uErr == nil && updatedUser != nil {
				user = updatedUser
			}
		}
	}

	if !user.IsActive {
		return nil, nil, "", "", "", ErrAccountDeactivated
	}

	// 5. Create authoritative server session
	rawToken, err := GenerateSessionToken()
	if err != nil {
		return nil, nil, "", "", "", fmt.Errorf("failed to generate session token: %w", err)
	}
	csrfSecret, err := RandomString(32)
	if err != nil {
		return nil, nil, "", "", "", fmt.Errorf("failed to generate csrf secret: %w", err)
	}

	now := time.Now()
	var inactivityLimit, maxLifetime time.Duration
	if IsStaff(user.Role) {
		inactivityLimit = StaffInactivityLimit
		maxLifetime = StaffMaxLifetime
	} else {
		inactivityLimit = CustomerInactivityLimit
		maxLifetime = CustomerMaxLifetime
	}

	session := UserSession{
		UserID:       user.ID,
		TokenHash:    HashToken(rawToken),
		CSRFSecret:   csrfSecret,
		IPAddress:    ip,
		UserAgent:    userAgent,
		IsRevoked:    false,
		ExpiresAt:    now.Add(inactivityLimit),
		MaxExpiresAt: now.Add(maxLifetime),
	}

	if err := s.store.CreateSession(ctx, session); err != nil {
		if errors.Is(err, ErrAccountDeactivated) {
			return nil, nil, "", "", "", ErrAccountDeactivated
		}
		return nil, nil, "", "", "", fmt.Errorf("failed to create session: %w", err)
	}

	if IsStaff(user.Role) {
		_ = s.store.RecordAuditLog(ctx, AuditLogEntry{
			UserID:     &user.ID,
			ActorRole:  user.Role,
			Action:     "staff_login",
			Resource:   "auth",
			ResourceID: user.ID,
			IPAddress:  ip,
			Metadata: map[string]any{
				"email": user.Email,
			},
		})
	}

	csrfToken := GenerateCSRFToken(csrfSecret)
	returnURL := tx.ReturnURL
	if !IsSafeReturnURL(returnURL) || returnURL == "" {
		returnURL = "/"
	}
	return user, &session, rawToken, csrfToken, returnURL, nil
}

func (s *Service) ValidateSession(ctx context.Context, rawToken string, ip string) (*UserSession, *User, error) {
	if rawToken == "" {
		return nil, nil, ErrSessionNotFound
	}
	tokenHash := HashToken(rawToken)

	ses, user, err := s.store.GetSessionByTokenHash(ctx, tokenHash)
	if err != nil {
		return nil, nil, fmt.Errorf("session lookup failed: %w", err)
	}
	if ses == nil || user == nil {
		return nil, nil, ErrSessionNotFound
	}

	if ses.IsRevoked || !user.IsActive {
		return nil, nil, ErrSessionNotFound
	}

	now := time.Now()
	if now.After(ses.ExpiresAt) || now.After(ses.MaxExpiresAt) {
		return nil, nil, ErrSessionExpired
	}

	s.slideExpiration(ctx, ses, user, tokenHash, now)
	return ses, user, nil
}

func (s *Service) slideExpiration(ctx context.Context, ses *UserSession, user *User, tokenHash string, now time.Time) {
	var inactivityLimit time.Duration
	if IsStaff(user.Role) {
		inactivityLimit = StaffInactivityLimit
	} else {
		inactivityLimit = CustomerInactivityLimit
	}

	newExpiresAt := now.Add(inactivityLimit)
	if newExpiresAt.After(ses.MaxExpiresAt) {
		newExpiresAt = ses.MaxExpiresAt
	}

	ses.ExpiresAt = newExpiresAt
	ses.LastSeenAt = now

	_ = s.store.TouchSession(ctx, tokenHash, newExpiresAt)
}

func (s *Service) RevokeSession(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	tokenHash := HashToken(rawToken)
	return s.store.RevokeSessionByTokenHash(ctx, tokenHash)
}

func (s *Service) RevokeAllUserSessions(ctx context.Context, userID string) error {
	if userID == "" {
		return nil
	}
	_, err := s.store.RevokeSessionsByUserID(ctx, userID)
	return err
}

// UpdateUserRole enforces Downward Isolation & Upward Visibility when modifying user roles.
func (s *Service) UpdateUserRole(ctx context.Context, actor *User, targetUserID string, newRole string, ip string) error {
	if actor == nil || !IsStaff(actor.Role) {
		return ErrPermissionDenied
	}
	if !IsValidRole(newRole) {
		return errors.New("invalid role")
	}

	targetUser, err := s.store.GetUserByID(ctx, targetUserID)
	if err != nil {
		return fmt.Errorf("failed to fetch target user: %w", err)
	}
	if targetUser == nil {
		return errors.New("user not found")
	}

	// Downward Isolation: check if actor can manage target's current role AND target's new role
	if !CanManageRole(actor.Role, targetUser.Role) || !CanManageRole(actor.Role, newRole) {
		return ErrPermissionDenied
	}

	audit := &AuditLogEntry{
		UserID:     &actor.ID,
		ActorRole:  actor.Role,
		Action:     "update_user_role",
		Resource:   "app_user",
		ResourceID: targetUserID,
		IPAddress:  ip,
		Metadata: map[string]any{
			"previous_role": targetUser.Role,
			"new_role":      newRole,
			"target_email":  targetUser.Email,
		},
	}

	_, err = s.store.UpdateUserRoleAndRevokeSessions(ctx, targetUserID, newRole, audit)
	return err
}

// UpdateUserStatus updates an account's active status and revokes sessions on deactivation.
func (s *Service) UpdateUserStatus(ctx context.Context, actor *User, targetUserID string, isActive bool, ip string) error {
	if actor == nil || !IsStaff(actor.Role) {
		return ErrPermissionDenied
	}

	targetUser, err := s.store.GetUserByID(ctx, targetUserID)
	if err != nil {
		return fmt.Errorf("failed to fetch target user: %w", err)
	}
	if targetUser == nil {
		return errors.New("user not found")
	}

	// Downward Isolation: check status management permissions
	if !CanManageUserStatus(actor.Role, targetUser.Role) {
		return ErrPermissionDenied
	}

	if !isActive {
		audit := &AuditLogEntry{
			UserID:     &actor.ID,
			ActorRole:  actor.Role,
			Action:     "update_user_status",
			Resource:   "app_user",
			ResourceID: targetUserID,
			IPAddress:  ip,
			Metadata: map[string]any{
				"is_active":    false,
				"target_email": targetUser.Email,
			},
		}

		_, err = s.store.DeactivateUserAndRevokeSessions(ctx, targetUserID, actor.Role, actor.ID == targetUserID, audit)
		return err
	}

	audit := &AuditLogEntry{
		UserID:     &actor.ID,
		ActorRole:  actor.Role,
		Action:     "update_user_status",
		Resource:   "app_user",
		ResourceID: targetUserID,
		IPAddress:  ip,
		Metadata: map[string]any{
			"is_active":    true,
			"target_email": targetUser.Email,
		},
	}

	return s.store.ReactivateUser(ctx, targetUserID, actor.Role, audit)
}

// UpdateUserPermissions updates an employee's permissions (such as can_manage_inventory).
// Invariant: Only the store owner can update permissions, and permissions can only be granted to employees.
func (s *Service) UpdateUserPermissions(ctx context.Context, actor *User, targetUserID string, canManageInventory bool, ip string) error {
	if actor == nil || actor.Role != RoleOwner {
		return ErrPermissionDenied
	}

	audit := &AuditLogEntry{
		UserID:     &actor.ID,
		ActorRole:  actor.Role,
		Action:     "update_user_permissions",
		Resource:   "app_user",
		ResourceID: targetUserID,
		IPAddress:  ip,
		Metadata: map[string]any{
			"can_manage_inventory": canManageInventory,
		},
	}

	_, err := s.store.UpdateUserPermissions(ctx, actor.ID, targetUserID, canManageInventory, audit)
	return err
}

// DeactivateSelf allows an authenticated user to deactivate their own account, revoking all active sessions.
// If the user is the sole active store owner, deactivation is rejected to prevent permanent administrative lockout.
func (s *Service) DeactivateSelf(ctx context.Context, actor *User, ip string) error {
	if actor == nil {
		return ErrPermissionDenied
	}

	audit := &AuditLogEntry{
		UserID:     &actor.ID,
		ActorRole:  actor.Role,
		Action:     "user.self_deactivate",
		Resource:   "app_user",
		ResourceID: actor.ID,
		IPAddress:  ip,
		Metadata: map[string]any{
			"email":  actor.Email,
			"reason": "user_requested",
		},
	}

	_, err := s.store.DeactivateUserAndRevokeSessions(ctx, actor.ID, actor.Role, true, audit)
	return err
}

// ListUsers retrieves users respecting Downward Isolation.
// Owners can view all users; employees can view customers only.
func (s *Service) ListUsers(ctx context.Context, actor *User, filterRole string) ([]User, error) {
	if actor == nil || !IsStaff(actor.Role) {
		return nil, ErrPermissionDenied
	}

	if actor.Role == RoleEmployee {
		if filterRole != "" && filterRole != RoleCustomer {
			return nil, ErrPermissionDenied
		}
		filterRole = RoleCustomer
	}

	return s.store.ListUsers(ctx, filterRole)
}

// InspectAuditLogs retrieves audit logs respecting Downward Isolation:
// - Owner: full visibility over all system audit logs.
// - Employee / Customer: denied access (Downward Isolation).
func (s *Service) InspectAuditLogs(ctx context.Context, actor *User, limit int, offset int) ([]AuditLogEntry, error) {
	if actor == nil || actor.Role != RoleOwner {
		return nil, ErrPermissionDenied
	}
	if p, ok := s.store.(pagedStore); ok {
		return p.QueryAuditPage(ctx, actor.Role, limit, offset)
	}

	entries, err := s.store.QueryAuditLogs(ctx, limit, offset)
	if err != nil {
		return nil, err
	}

	var visible []AuditLogEntry
	for _, e := range entries {
		if CanInspectAuditLogs(actor.Role, e.ActorRole) {
			visible = append(visible, e)
		}
	}
	return visible, nil
}

// BootstrapInitialOwner implements the restricted one-time operator bootstrap per ADR 006 / ADR 005.
func (s *Service) BootstrapInitialOwner(ctx context.Context, targetEmail string) (bool, error) {
	targetEmail = strings.TrimSpace(targetEmail)
	if targetEmail == "" {
		return false, nil
	}

	// 1. Invariant: Disabled permanently if any owner already exists
	ownerCount, err := s.store.CountOwners(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to check existing owners: %w", err)
	}
	if ownerCount > 0 {
		return false, nil
	}

	// 2. Target must already exist from Google sign-in with verified email
	targetUser, err := s.store.GetUserByEmail(ctx, targetEmail)
	if err != nil {
		return false, fmt.Errorf("failed to lookup bootstrap user: %w", err)
	}
	if targetUser == nil || targetUser.Email == "" {
		return false, ErrBootstrapNotAllowed
	}

	// 3. Promote target user to owner
	if err := s.store.UpdateUserRole(ctx, targetUser.ID, RoleOwner); err != nil {
		return false, fmt.Errorf("failed to promote initial owner: %w", err)
	}

	if _, err := s.store.RevokeSessionsByUserID(ctx, targetUser.ID); err != nil {
		_ = s.store.UpdateUserRole(ctx, targetUser.ID, RoleCustomer)
		return false, fmt.Errorf("failed to revoke previous sessions for bootstrap target: %w", err)
	}

	// Record immutable audit entry
	_ = s.store.RecordAuditLog(ctx, AuditLogEntry{
		UserID:     &targetUser.ID,
		ActorRole:  "system_bootstrap",
		Action:     "initial_owner_bootstrapped",
		Resource:   "app_user",
		ResourceID: targetUser.ID,
		IPAddress:  "127.0.0.1",
		Metadata: map[string]any{
			"email": targetUser.Email,
			"sub":   targetUser.GoogleSub,
		},
	})

	return true, nil
}

func (s *Service) UpdateProfileName(ctx context.Context, userID string, name string, tokenHash string) (*User, error) {
	_ = tokenHash
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 120 {
		return nil, ErrInvalidDisplayName
	}
	updater, ok := s.store.(interface {
		UpdateUserName(context.Context, string, string) (*User, error)
	})
	if !ok {
		return nil, errors.New("profile updates are unavailable")
	}
	return updater.UpdateUserName(ctx, userID, trimmed)
}
