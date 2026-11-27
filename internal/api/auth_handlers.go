package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/githubapp"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type GoogleUserInfo struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	VerifiedEmail bool   `json:"verified_email"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
}

type RegisterRequest struct {
	Email           string `json:"email"`
	Password        string `json:"password"`
	Name            string `json:"name"`
	InvitationToken string `json:"invitation_token,omitempty"`
}

type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	MFACode  string `json:"mfa_code,omitempty"`
}

type MFASetupResponse struct {
	Secret    string `json:"secret"`
	QRCodeURL string `json:"qr_code_url"`
}

type MFAVerifyRequest struct {
	Code   string `json:"code"`
	Secret string `json:"secret,omitempty"`
}

// activatePendingMemberships converts any pending organization invitations for the user to active status
func (s *Server) activatePendingMemberships(userID string) error {
	now := time.Now()
	return s.db.Model(&models.OrgMember{}).
		Where("user_id = ? AND status = ?", userID, models.MemberStatusPending).
		Updates(map[string]any{
			"status":    models.MemberStatusActive,
			"joined_at": &now,
		}).Error
}

// Register creates a new email/password account. Organizations are NOT
// auto-created here -- the user must explicitly create or be invited to one.
func (s *Server) Register(w http.ResponseWriter, r *http.Request) {
	var req RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	if req.Email == "" || len(req.Password) < 6 {
		jsonError(w, http.StatusBadRequest, "Valid email and password (min 6 chars) required")
		return
	}

	var existing models.User
	lookupErr := s.db.Where("email = ?", req.Email).First(&existing).Error
	if lookupErr == nil && existing.IsBlocked {
		jsonError(w, http.StatusForbidden, "Your account access has been blocked. Contact support.")
		return
	}
	if lookupErr == nil && (req.InvitationToken == "" || existing.PasswordHash != "" || existing.GoogleID != nil || existing.GitHubID != nil) {
		jsonError(w, http.StatusConflict, "User with this email already exists")
		return
	}
	if lookupErr != nil && !errors.Is(lookupErr, gorm.ErrRecordNotFound) {
		log.Printf("Registration account lookup failed: %v", lookupErr)
		jsonError(w, http.StatusInternalServerError, "Failed to look up account")
		return
	}
	if req.InvitationToken != "" && (lookupErr != nil || s.validateInvitation(s.db, req.InvitationToken, existing.ID) != nil) {
		jsonError(w, http.StatusBadRequest, "Invalid or expired invitation. Ask your administrator to resend it.")
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	name := req.Name
	if name == "" {
		name = strings.Split(req.Email, "@")[0]
	}

	user := models.User{
		ID:           fmt.Sprintf("usr-%d", time.Now().UnixNano()),
		Email:        req.Email,
		PasswordHash: string(hashedPassword),
		Name:         name,
		MFAEnabled:   false,
		HasPassword:  true,
	}

	if req.InvitationToken != "" {
		user.ID = existing.ID
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if req.InvitationToken != "" {
			var pendingUser models.User
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&pendingUser, "id = ?", existing.ID).Error; err != nil {
				return err
			}
			if pendingUser.IsBlocked || pendingUser.PasswordHash != "" || pendingUser.GoogleID != nil || pendingUser.GitHubID != nil {
				return errors.New("invited account has already been claimed")
			}
			if err := s.validateInvitation(tx, req.InvitationToken, existing.ID); err != nil {
				return err
			}
			if err := tx.Model(&pendingUser).Updates(map[string]any{"password_hash": string(hashedPassword), "name": name}).Error; err != nil {
				return err
			}
			pendingUser.PasswordHash, pendingUser.Name, pendingUser.HasPassword = string(hashedPassword), name, true
			user = pendingUser
		} else if err := tx.Create(&user).Error; err != nil {
			return err
		}
		return tx.Model(&models.OrgMember{}).Where("user_id = ? AND status = ?", user.ID, models.MemberStatusPending).
			Updates(map[string]any{"status": models.MemberStatusActive, "joined_at": time.Now()}).Error
	})
	if err != nil {
		log.Printf("Registration failed: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to create or activate account")
		return
	}

	token, err := auth.GenerateJWT(&user, s.cfg.JWTSecret)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to generate token")
		return
	}

	jsonResponse(w, http.StatusCreated, map[string]any{
		"token": token,
		"user":  user,
	})
}

// Login authenticates email/password with optional MFA check
func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	var req LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	var user models.User
	if err := s.db.Where("email = ?", req.Email).First(&user).Error; err != nil {
		jsonError(w, http.StatusUnauthorized, "Invalid email or password")
		return
	}

	if user.PasswordHash == "" {
		jsonError(w, http.StatusBadRequest, "This account uses social sign-in. Please sign in with GitHub or Google.")
		return
	}
	user.HasPassword = true

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		jsonError(w, http.StatusUnauthorized, "Invalid email or password")
		return
	}
	if user.IsBlocked {
		jsonError(w, http.StatusForbidden, "Your account access has been blocked. Contact support.")
		return
	}

	// If MFA is enabled on email/password account
	if user.MFAEnabled {
		if req.MFACode == "" {
			jsonResponse(w, http.StatusOK, map[string]any{
				"mfa_required": true,
				"message":      "MFA token required",
			})
			return
		}

		valid := totp.Validate(req.MFACode, user.MFASecret)
		if !valid {
			jsonError(w, http.StatusUnauthorized, "Invalid MFA code")
			return
		}
	}

	s.activatePendingMemberships(user.ID)

	token, err := auth.GenerateJWT(&user, s.cfg.JWTSecret)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to generate token")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]any{
		"token": token,
		"user":  user,
	})
}

func (s *Server) getGoogleOAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     s.cfg.GoogleClientID,
		ClientSecret: s.cfg.GoogleClientSecret,
		RedirectURL:  s.cfg.BackendURL + "/api/v1/auth/google/callback",
		Scopes: []string{
			"https://www.googleapis.com/auth/userinfo.email",
			"https://www.googleapis.com/auth/userinfo.profile",
		},
		Endpoint: google.Endpoint,
	}
}

// GoogleLogin redirects user to Google Consent Screen
func (s *Server) GoogleLogin(w http.ResponseWriter, r *http.Request) {
	oauthConfig := s.getGoogleOAuthConfig()
	if oauthConfig.ClientID == "" {
		jsonError(w, http.StatusBadRequest, "GOOGLE_CLIENT_ID is not configured")
		return
	}
	url := oauthConfig.AuthCodeURL("state-random-token", oauth2.AccessTypeOffline)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// GoogleCallback exchanges code for Google profile and issues JWT
func (s *Server) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	if code == "" {
		jsonError(w, http.StatusBadRequest, "Missing OAuth code")
		return
	}

	oauthConfig := s.getGoogleOAuthConfig()
	token, err := oauthConfig.Exchange(context.Background(), code)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to exchange token: %v", err))
		return
	}

	resp, err := http.Get("https://www.googleapis.com/oauth2/v2/userinfo?access_token=" + token.AccessToken)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to get user info from Google")
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to read Google response")
		return
	}

	var gUser GoogleUserInfo
	if err := json.Unmarshal(body, &gUser); err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to parse Google user")
		return
	}

	// Upsert user in Postgres
	var user models.User
	result := s.db.Where("email = ?", gUser.Email).First(&user)
	if errorsIsNotFound(result.Error) {
		googleID := gUser.ID
		user = models.User{
			ID:        fmt.Sprintf("usr-%d", time.Now().UnixNano()),
			Email:     gUser.Email,
			Name:      gUser.Name,
			AvatarURL: gUser.Picture,
			GoogleID:  &googleID,
		}
		if err := s.db.Create(&user).Error; err != nil {
			jsonError(w, http.StatusInternalServerError, "Failed to create user record")
			return
		}
	} else if result.Error == nil {
		if user.IsBlocked {
			jsonError(w, http.StatusForbidden, "Your account access has been blocked. Contact support.")
			return
		}
		googleID := gUser.ID
		user.Name = gUser.Name
		user.AvatarURL = gUser.Picture
		user.GoogleID = &googleID
		s.db.Save(&user)
	}

	if user.IsBlocked {
		jsonError(w, http.StatusForbidden, "Your account access has been blocked. Contact support.")
		return
	}
	s.activatePendingMemberships(user.ID)

	jwtToken, err := auth.GenerateJWT(&user, s.cfg.JWTSecret)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to generate session token")
		return
	}

	redirectTarget := fmt.Sprintf("%s?token=%s", s.cfg.FrontendURL, jwtToken)
	http.Redirect(w, r, redirectTarget, http.StatusTemporaryRedirect)
}

// GenerateMFASetup generates TOTP secret and QR code for Authenticator apps
func (s *Server) GenerateMFASetup(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var user models.User
	if err := s.db.Where("id = ?", u.ID).First(&user).Error; err != nil {
		jsonError(w, http.StatusNotFound, "User not found")
		return
	}

	if user.GoogleID != nil && user.PasswordHash == "" {
		jsonError(w, http.StatusBadRequest, "MFA is managed by Google for Google SSO logins")
		return
	}

	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "Vault Backup",
		AccountName: user.Email,
	})
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to generate MFA key")
		return
	}

	var buf bytes.Buffer
	img, err := key.Image(200, 200)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to generate QR code image")
		return
	}
	_ = png.Encode(&buf, img)
	qrBase64 := fmt.Sprintf("data:image/png;base64,%s", base64.StdEncoding.EncodeToString(buf.Bytes()))

	jsonResponse(w, http.StatusOK, MFASetupResponse{
		Secret:    key.Secret(),
		QRCodeURL: qrBase64,
	})
}

// EnableMFA verifies and enables MFA
func (s *Server) EnableMFA(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var req MFAVerifyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Secret == "" || req.Code == "" {
		jsonError(w, http.StatusBadRequest, "Missing code or secret")
		return
	}

	valid := totp.Validate(req.Code, req.Secret)
	if !valid {
		jsonError(w, http.StatusBadRequest, "Invalid MFA verification code")
		return
	}

	if err := s.db.Model(&models.User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"mfa_enabled": true,
		"mfa_secret":  req.Secret,
	}).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to save MFA status")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{"message": "MFA enabled successfully"})
}

// DisableMFA removes MFA
func (s *Server) DisableMFA(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	if err := s.db.Model(&models.User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"mfa_enabled": false,
		"mfa_secret":  "",
	}).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to disable MFA")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{"message": "MFA disabled successfully"})
}

// GetCurrentUser returns authenticated user details
func (s *Server) GetCurrentUser(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var user models.User
	if err := s.db.Where("id = ?", u.ID).First(&user).Error; err != nil {
		jsonError(w, http.StatusNotFound, "User not found")
		return
	}

	user.HasPassword = user.PasswordHash != ""
	jsonResponse(w, http.StatusOK, map[string]any{
		"user": user,
	})
}

// UpdateProfileRequest allows a user to change their display name.
// Email changes are intentionally excluded to avoid breaking login/identity
// without a verification flow.
type UpdateProfileRequest struct {
	Name string `json:"name"`
}

// UpdateProfile updates the authenticated user's display name.
func (s *Server) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var req UpdateProfileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		jsonError(w, http.StatusBadRequest, "Name cannot be empty")
		return
	}

	var user models.User
	if err := s.db.Where("id = ?", u.ID).First(&user).Error; err != nil {
		jsonError(w, http.StatusNotFound, "User not found")
		return
	}

	user.Name = strings.TrimSpace(req.Name)
	if err := s.db.Save(&user).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to update profile")
		return
	}

	user.HasPassword = user.PasswordHash != ""
	jsonResponse(w, http.StatusOK, map[string]any{"user": user})
}

// ChangePasswordRequest carries the current and desired password for
// email/password-authenticated users.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ChangePassword lets an email/password user rotate their password after
// verifying their current one. Not available to Google SSO accounts.
func (s *Server) ChangePassword(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var req ChangePasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if len(req.NewPassword) < 6 {
		jsonError(w, http.StatusBadRequest, "New password must be at least 6 characters")
		return
	}

	var user models.User
	if err := s.db.Where("id = ?", u.ID).First(&user).Error; err != nil {
		jsonError(w, http.StatusNotFound, "User not found")
		return
	}

	if user.PasswordHash == "" {
		jsonError(w, http.StatusBadRequest, "Password changes are not available for social sign-in accounts")
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.CurrentPassword)); err != nil {
		jsonError(w, http.StatusUnauthorized, "Current password is incorrect")
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	user.PasswordHash = string(hashedPassword)
	if err := s.db.Save(&user).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to update password")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{"message": "Password updated successfully"})
}

// --- Organization Management Endpoints ---

type CreateOrgRequest struct {
	Name string `json:"name"`
}

type UpdateOrgRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Website     string `json:"website"`
}

type InviteMemberRequest struct {
	Email string         `json:"email"`
	Role  models.OrgRole `json:"role"`
}

type UpdateMemberRoleRequest struct {
	Role models.OrgRole `json:"role"`
}

type TransferOwnershipRequest struct {
	MemberID string `json:"member_id"`
}

// findMembership is a helper to look up the current user's org membership.
func (s *Server) findMembership(userID string) (*models.OrgMember, error) {
	var member models.OrgMember
	if err := s.db.Where("user_id = ?", userID).First(&member).Error; err != nil {
		return nil, err
	}
	return &member, nil
}

// CreateOrganization lets an authenticated user explicitly create a new
// organization. The creator is automatically assigned the Owner role with Active status.
func (s *Server) CreateOrganization(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	if _, err := s.findMembership(u.ID); err == nil {
		jsonError(w, http.StatusConflict, "You already belong to an organization")
		return
	}

	var req CreateOrgRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		jsonError(w, http.StatusBadRequest, "Organization name is required")
		return
	}

	org := models.Organization{
		ID:   fmt.Sprintf("org-%d", time.Now().UnixNano()),
		Name: strings.TrimSpace(req.Name),
	}

	if err := s.db.Create(&org).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to create organization")
		return
	}

	now := time.Now()
	ownerMember := models.OrgMember{
		ID:        fmt.Sprintf("mem-%d", time.Now().UnixNano()),
		OrgID:     org.ID,
		UserID:    u.ID,
		Role:      models.RoleOwner,
		Status:    models.MemberStatusActive,
		JoinedAt:  &now,
		CreatedAt: now,
	}
	if err := s.db.Create(&ownerMember).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to assign owner role")
		return
	}

	jsonResponse(w, http.StatusCreated, org)
}

// GetCurrentOrg retrieves the active organization details including seat counts.
// Returns 404 if the user does not yet belong to an organization.
func (s *Server) GetCurrentOrg(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	member, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusNotFound, "You do not belong to an organization yet")
		return
	}

	var org models.Organization
	if err := s.db.Preload("Members.User").Where("id = ?", member.OrgID).First(&org).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Organization not found")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]any{
		"organization": effectiveOrganizationResponse(org),
		"your_role":    member.Role,
	})
}

func effectiveOrganizationResponse(org models.Organization) models.Organization {
	return org
}

// UpdateOrganization allows Owners/Admins to edit the organization's
// display name, description, and website. Empty fields are ignored so
// clients can send partial updates.
func (s *Server) UpdateOrganization(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	member, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "No organization found")
		return
	}

	if !member.Role.CanManageOrgSettings() {
		jsonError(w, http.StatusForbidden, "Only owners or admins can edit organization settings")
		return
	}

	var req UpdateOrgRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid payload")
		return
	}

	updates := map[string]any{}
	if name := strings.TrimSpace(req.Name); name != "" {
		updates["name"] = name
	}
	// Description/website are allowed to be cleared, so accept as-is.
	updates["description"] = strings.TrimSpace(req.Description)
	updates["website"] = strings.TrimSpace(req.Website)

	if err := s.db.Model(&models.Organization{}).Where("id = ?", member.OrgID).Updates(updates).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to update organization")
		return
	}

	var org models.Organization
	if err := s.db.Preload("Members.User").Where("id = ?", member.OrgID).First(&org).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to reload organization")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]any{
		"organization": effectiveOrganizationResponse(org),
		"your_role":    member.Role,
	})
}

// DeleteOrganization permanently deletes the organization, its memberships,
// and connected cloud accounts. Only the Owner may perform this action.
func (s *Server) DeleteOrganization(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	member, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "No organization found")
		return
	}

	if member.Role != models.RoleOwner {
		jsonError(w, http.StatusForbidden, "Only the organization owner can delete the organization")
		return
	}

	if !s.removeOrgGitHubInstallations(w, r, member.OrgID) {
		return
	}

	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("org_id = ?", member.OrgID).Delete(&models.GitHubReadinessReport{}).Error; err != nil {
			return err
		}
		return tx.Select("Members", "Accounts").Delete(&models.Organization{ID: member.OrgID}).Error
	}); err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to delete organization")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// removeOrgGitHubInstallations deletes the organization's GitHub connections
// and uninstalls the App on GitHub (best effort) so no orphaned installations
// keep receiving webhooks. Archives in customer S3 buckets are untouched.
func (s *Server) removeOrgGitHubInstallations(w http.ResponseWriter, r *http.Request, orgID string) bool {
	var installations []models.GitHubInstallation
	if err := s.db.Where("org_id = ?", orgID).Find(&installations).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to delete organization")
		return false
	}
	var client *githubapp.Client
	for _, installation := range installations {
		if err := githubbackup.RemoveInstallation(s.db, orgID, installation.ID); err != nil {
			if errors.Is(err, githubbackup.ErrInstallationBusy) {
				jsonError(w, http.StatusConflict, "A GitHub backup or restore is still running. Try deleting the organization again once it finishes.")
				return false
			}
			log.Printf("Failed to remove GitHub installation %d while deleting org %s: %v", installation.InstallationID, orgID, err)
			jsonError(w, http.StatusInternalServerError, "Failed to delete organization")
			return false
		}
		if installation.Status == "removed" {
			continue
		}
		if client == nil {
			var err error
			if client, err = githubapp.NewClient(s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey); err != nil {
				log.Printf("Could not uninstall GitHub installation %d for deleted org %s: %v", installation.InstallationID, orgID, err)
				continue
			}
		}
		if err := client.DeleteInstallation(r.Context(), installation.InstallationID); err != nil {
			log.Printf("Could not uninstall GitHub installation %d for deleted org %s: %v", installation.InstallationID, orgID, err)
		}
	}
	return true
}

// TransferOwnership lets the current Owner hand off ownership to another
// active member. The previous Owner is demoted to Admin.
func (s *Server) TransferOwnership(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	member, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "No organization found")
		return
	}

	if member.Role != models.RoleOwner {
		jsonError(w, http.StatusForbidden, "Only the current owner can transfer ownership")
		return
	}

	var req TransferOwnershipRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.MemberID) == "" {
		jsonError(w, http.StatusBadRequest, "member_id is required")
		return
	}

	var target models.OrgMember
	if err := s.db.Where("id = ? AND org_id = ?", req.MemberID, member.OrgID).First(&target).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Target member not found")
		return
	}

	if target.Status != models.MemberStatusActive {
		jsonError(w, http.StatusBadRequest, "Target member must have an active account before receiving ownership")
		return
	}

	if target.ID == member.ID {
		jsonError(w, http.StatusBadRequest, "You already own this organization")
		return
	}

	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.OrgMember{}).Where("id = ?", member.ID).Update("role", models.RoleAdmin).Error; err != nil {
			return err
		}
		return tx.Model(&models.OrgMember{}).Where("id = ?", target.ID).Update("role", models.RoleOwner).Error
	})
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to transfer ownership")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]any{
		"message": "Ownership transferred successfully",
	})
}

// InviteMember adds a user to the organization respecting tier seat limits.
// The new member starts in Pending status until they log in or register.
func (s *Server) InviteMember(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var req InviteMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		jsonError(w, http.StatusBadRequest, "Valid email required")
		return
	}

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))

	address, parseErr := mail.ParseAddress(req.Email)
	if parseErr != nil || address.Address != req.Email {
		jsonError(w, http.StatusBadRequest, "Valid email required")
		return
	}
	if s.cfg.SMTPHost == "" {
		jsonError(w, http.StatusServiceUnavailable, "Invitation email delivery is not configured")
		return
	}
	if req.Role == "" {
		req.Role = models.RoleViewer
	}
	if !req.Role.IsValidInviteRole() {
		jsonError(w, http.StatusBadRequest, "Role must be one of: admin, maintainer, viewer")
		return
	}

	currentMember, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "Organization not found")
		return
	}

	if !currentMember.Role.CanManageMembers() {
		jsonError(w, http.StatusForbidden, "Only owners or admins can invite members")
		return
	}

	var org models.Organization
	if err := s.db.Where("id = ?", currentMember.OrgID).First(&org).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Org not found")
		return
	}

	// Find or create the invited user
	var targetUser models.User
	err = s.db.Where("email = ?", req.Email).First(&targetUser).Error
	if errorsIsNotFound(err) {
		targetUser = models.User{
			ID:    fmt.Sprintf("usr-%d", time.Now().UnixNano()),
			Email: req.Email,
			Name:  strings.Split(req.Email, "@")[0],
		}
		if err := s.db.Create(&targetUser).Error; err != nil {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to register invited user: %v", err))
			return
		}
	} else if err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to look up invited user: %v", err))
		return
	}

	// Check if already in ANY org
	var existingMembership models.OrgMember
	if err := s.db.Where("user_id = ?", targetUser.ID).First(&existingMembership).Error; err == nil {
		if existingMembership.OrgID == org.ID {
			jsonError(w, http.StatusConflict, "User is already a member of this organization")
		} else {
			jsonError(w, http.StatusConflict, "User already belongs to a different organization")
		}
		return
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Printf("Failed to check invited user membership: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to check existing membership")
		return
	}

	now := time.Now()
	newMember := models.OrgMember{
		ID:        fmt.Sprintf("mem-%d", time.Now().UnixNano()),
		OrgID:     org.ID,
		UserID:    targetUser.ID,
		Role:      req.Role,
		Status:    models.MemberStatusPending,
		InvitedAt: &now,
		CreatedAt: now,
	}

	if err := s.db.Create(&newMember).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to add member to organization: %v", err))
		return
	}

	newMember.User = &targetUser
	if err := s.sendInvitationEmail(&org, &newMember, targetUser.Email); err != nil {
		log.Printf("Invitation email delivery failed for member %s: %v", newMember.ID, err)
		jsonError(w, http.StatusBadGateway, "Invitation saved, but email delivery failed. Use Resend invitation after checking your mail service.")
		return
	}
	jsonResponse(w, http.StatusCreated, newMember)
}

// ResendInvite submits another email for a pending member.
func (s *Server) ResendInvite(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	memberID := chi.URLParam(r, "id")

	currentMember, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "No organization found")
		return
	}

	if !currentMember.Role.CanManageMembers() {
		jsonError(w, http.StatusForbidden, "Permission denied")
		return
	}

	var targetMember models.OrgMember
	if err := s.db.Preload("User").Where("id = ? AND org_id = ?", memberID, currentMember.OrgID).First(&targetMember).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Member not found")
		return
	}

	if targetMember.Status == models.MemberStatusActive {
		jsonError(w, http.StatusBadRequest, "User has already verified and joined the organization")
		return
	}

	if targetMember.User == nil {
		jsonError(w, http.StatusInternalServerError, "Invited user not found")
		return
	}
	var org models.Organization
	if err := s.db.First(&org, "id = ?", currentMember.OrgID).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to load invitation organization")
		return
	}
	if s.cfg.SMTPHost == "" {
		jsonError(w, http.StatusServiceUnavailable, "Invitation email delivery is not configured")
		return
	}
	if err := s.sendInvitationEmail(&org, &targetMember, targetMember.User.Email); err != nil {
		log.Printf("Resent invitation email delivery failed for member %s: %v", targetMember.ID, err)
		jsonError(w, http.StatusBadGateway, "Invitation email could not be sent. Check your mail service and try again.")
		return
	}
	now := time.Now()
	if err := s.db.Model(&targetMember).Update("invited_at", &now).Error; err != nil {
		log.Printf("Invitation was emailed but timestamp update failed: %v", err)
		jsonError(w, http.StatusInternalServerError, "Invitation email was submitted, but its timestamp could not be updated")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{
		"message": fmt.Sprintf("Invitation email submitted to the mail service for %s", targetMember.User.Email),
	})
}

// UpdateMemberRole changes the role of an existing member. Owners can assign
// any invitable role; Admins may only assign Maintainer/Viewer. The Owner's
// own role cannot be changed here (use TransferOwnership instead).
func (s *Server) UpdateMemberRole(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	memberID := chi.URLParam(r, "id")

	currentMember, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "No organization found")
		return
	}

	if !currentMember.Role.CanManageMembers() {
		jsonError(w, http.StatusForbidden, "Permission denied")
		return
	}

	var req UpdateMemberRoleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid payload")
		return
	}

	if !currentMember.Role.CanAssignRole(req.Role) {
		jsonError(w, http.StatusForbidden, "You are not permitted to assign this role")
		return
	}

	var targetMember models.OrgMember
	if err := s.db.Where("id = ? AND org_id = ?", memberID, currentMember.OrgID).First(&targetMember).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Member not found")
		return
	}

	if targetMember.Role == models.RoleOwner {
		jsonError(w, http.StatusForbidden, "Use ownership transfer to change the owner's role")
		return
	}

	if targetMember.ID == currentMember.ID {
		jsonError(w, http.StatusBadRequest, "You cannot change your own role")
		return
	}

	if err := s.db.Model(&targetMember).Update("role", req.Role).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to update member role")
		return
	}

	jsonResponse(w, http.StatusOK, map[string]any{
		"message": "Member role updated successfully",
		"role":    req.Role,
	})
}

// RemoveMember removes a user from an organization
func (s *Server) RemoveMember(w http.ResponseWriter, r *http.Request) {
	u := auth.GetUserFromContext(r.Context())
	if u == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	memberID := chi.URLParam(r, "id")

	currentMember, err := s.findMembership(u.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "No organization found")
		return
	}

	if !currentMember.Role.CanManageMembers() {
		jsonError(w, http.StatusForbidden, "Permission denied")
		return
	}

	var targetMember models.OrgMember
	if err := s.db.Where("id = ? AND org_id = ?", memberID, currentMember.OrgID).First(&targetMember).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Member not found")
		return
	}

	if targetMember.Role == models.RoleOwner {
		jsonError(w, http.StatusForbidden, "The organization owner cannot be removed")
		return
	}

	if err := s.db.Delete(&targetMember).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to remove member")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func errorsIsNotFound(err error) bool {
	return err == gorm.ErrRecordNotFound
}
