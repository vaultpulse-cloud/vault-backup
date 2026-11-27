package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Check the database on every protected request so blocking and role revocation
// take effect for existing sessions, not just newly issued tokens.
func (s *Server) requireEnabledUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			jsonError(w, http.StatusUnauthorized, "Sign in required")
			return
		}
		claims, err := auth.ParseJWT(strings.TrimPrefix(header, "Bearer "), s.cfg.JWTSecret)
		if err != nil {
			jsonError(w, http.StatusUnauthorized, "Invalid or expired session")
			return
		}
		var user models.User
		if err := s.db.First(&user, "id = ?", claims.UserID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				jsonError(w, http.StatusUnauthorized, "Account no longer exists")
			} else {
				log.Printf("load session user: %v", err)
				jsonError(w, http.StatusInternalServerError, "Unable to verify account access")
			}
			return
		}
		if user.IsBlocked {
			jsonError(w, http.StatusForbidden, "Your account access has been blocked. Contact support.")
			return
		}
		if claims.SessionVersion != user.SessionVersion {
			jsonError(w, http.StatusUnauthorized, "Session revoked. Please sign in again.")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), auth.UserContextKey, &user)))
	})
}

func (s *Server) requireSuperAdmin(w http.ResponseWriter, r *http.Request) (*models.User, bool) {
	ctxUser := auth.GetUserFromContext(r.Context())
	if ctxUser == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return nil, false
	}
	var user models.User
	if err := s.db.First(&user, "id = ?", ctxUser.ID).Error; err != nil {
		log.Printf("load superadmin: %v", err)
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return nil, false
	}
	if !user.IsSuperAdmin || user.IsBlocked {
		jsonError(w, http.StatusForbidden, "Super admin access required")
		return nil, false
	}
	return &user, true
}

type AdminGitHubMetrics struct {
	GitHubInstallations  int64 `json:"github_installations"`
	Repositories         int64 `json:"repositories"`
	SelectedRepositories int64 `json:"selected_repositories"`
	Snapshots            int64 `json:"snapshots"`
	FailedBackups        int64 `json:"failed_backups"`
	Restores             int64 `json:"restores"`
	StorageTargets       int64 `json:"storage_targets"`
}

type SuperAdminOrgSummary struct {
	AdminGitHubMetrics
	ID             string `json:"id"`
	Name           string `json:"name"`
	ActiveMembers  int    `json:"active_members"`
	PendingInvites int    `json:"pending_invites"`
	OwnerEmail     string `json:"owner_email"`
}

type AdminMembership struct {
	OrgID   string              `json:"org_id"`
	OrgName string              `json:"org_name"`
	Role    models.OrgRole      `json:"role"`
	Status  models.MemberStatus `json:"status"`
}

type SuperAdminUserSummary struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Email        string            `json:"email"`
	MFAEnabled   bool              `json:"mfa_enabled"`
	IsGoogleUser bool              `json:"is_google_user"`
	IsGitHubUser bool              `json:"is_github_user"`
	IsSuperAdmin bool              `json:"is_super_admin"`
	IsBlocked    bool              `json:"is_blocked"`
	CreatedAt    time.Time         `json:"created_at"`
	Memberships  []AdminMembership `json:"memberships"`
}

type SuperAdminOverview struct {
	Totals struct {
		AdminGitHubMetrics
		Organizations int64 `json:"organizations"`
		Users         int64 `json:"users"`
		BlockedUsers  int64 `json:"blocked_users"`
	} `json:"totals"`
	Organizations []SuperAdminOrgSummary  `json:"organizations"`
	RecentUsers   []SuperAdminUserSummary `json:"recent_users"`
}

func (s *Server) adminMetrics(orgID string) (AdminGitHubMetrics, error) {
	var metrics AdminGitHubMetrics
	installations := s.db.Model(&models.GitHubInstallation{}).Where("status = ?", "active")
	repositories := s.db.Model(&models.GitHubRepository{}).
		Joins("JOIN git_hub_installations i ON i.id = git_hub_repositories.installation_id").
		Where("git_hub_repositories.available = ? AND i.status = ?", true, "active")
	backups := s.db.Model(&models.GitHubBackupRun{}).
		Joins("JOIN git_hub_repositories r ON r.id = git_hub_backup_runs.repository_id").
		Joins("JOIN git_hub_installations i ON i.id = r.installation_id")
	restores := s.db.Model(&models.GitHubRestoreRun{}).
		Joins("JOIN git_hub_backup_runs b ON b.id = git_hub_restore_runs.backup_run_id").
		Joins("JOIN git_hub_repositories r ON r.id = b.repository_id").
		Joins("JOIN git_hub_installations i ON i.id = r.installation_id")
	storage := s.db.Model(&models.GitHubStorageDestination{})
	if orgID != "" {
		installations = installations.Where("org_id = ?", orgID)
		repositories = repositories.Where("i.org_id = ?", orgID)
		backups = backups.Where("i.org_id = ?", orgID)
		restores = restores.Where("i.org_id = ?", orgID)
		storage = storage.Where("org_id = ?", orgID)
	}
	queries := []struct {
		query  *gorm.DB
		result *int64
	}{
		{installations, &metrics.GitHubInstallations},
		{repositories, &metrics.Repositories},
		{repositories.Session(&gorm.Session{}).Where("git_hub_repositories.backup_enabled = ?", true), &metrics.SelectedRepositories},
		{backups.Session(&gorm.Session{}).Where("git_hub_backup_runs.status = ? AND git_hub_backup_runs.s3_key <> ''", "completed"), &metrics.Snapshots},
		{backups.Session(&gorm.Session{}).Where("git_hub_backup_runs.status = ?", "failed"), &metrics.FailedBackups},
		{restores, &metrics.Restores},
		{storage, &metrics.StorageTargets},
	}
	for _, query := range queries {
		if err := query.query.Count(query.result).Error; err != nil {
			return metrics, err
		}
	}
	return metrics, nil
}

func (s *Server) GetSuperAdminOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	var overview SuperAdminOverview
	fail := func(err error) {
		log.Printf("superadmin overview: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to load platform overview")
	}
	var orgs []models.Organization
	if err := s.db.Preload("Members.User").Order("created_at desc, id").Find(&orgs).Error; err != nil {
		fail(err)
		return
	}
	var users []models.User
	if err := s.db.Preload("Memberships").Order("created_at desc, id").Find(&users).Error; err != nil {
		fail(err)
		return
	}
	metrics, err := s.adminMetrics("")
	if err != nil {
		fail(err)
		return
	}
	overview.Totals.AdminGitHubMetrics = metrics
	overview.Totals.Organizations, overview.Totals.Users = int64(len(orgs)), int64(len(users))
	orgByID := map[string]models.Organization{}
	overview.Organizations = make([]SuperAdminOrgSummary, 0, len(orgs))
	for _, org := range orgs {
		orgByID[org.ID] = org
		metrics, err := s.adminMetrics(org.ID)
		if err != nil {
			fail(err)
			return
		}
		summary := SuperAdminOrgSummary{AdminGitHubMetrics: metrics, ID: org.ID, Name: org.Name}
		for _, member := range org.Members {
			if member.Status == models.MemberStatusActive {
				summary.ActiveMembers++
			} else {
				summary.PendingInvites++
			}
			if member.Role == models.RoleOwner && member.User != nil {
				summary.OwnerEmail = member.User.Email
			}
		}
		overview.Organizations = append(overview.Organizations, summary)
	}
	overview.RecentUsers = make([]SuperAdminUserSummary, 0, len(users))
	for _, user := range users {
		if user.IsBlocked {
			overview.Totals.BlockedUsers++
		}
		summary := SuperAdminUserSummary{ID: user.ID, Name: user.Name, Email: user.Email,
			MFAEnabled: user.MFAEnabled, IsGoogleUser: user.GoogleID != nil, IsGitHubUser: user.GitHubID != nil,
			IsSuperAdmin: user.IsSuperAdmin, IsBlocked: user.IsBlocked, CreatedAt: user.CreatedAt, Memberships: []AdminMembership{}}
		for _, member := range user.Memberships {
			org := orgByID[member.OrgID]
			summary.Memberships = append(summary.Memberships, AdminMembership{OrgID: member.OrgID, OrgName: org.Name,
				Role: member.Role, Status: member.Status})
		}
		overview.RecentUsers = append(overview.RecentUsers, summary)
	}
	jsonResponse(w, http.StatusOK, overview)
}

func decodeAdminRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request body")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		jsonError(w, http.StatusBadRequest, "Expected one JSON object")
		return false
	}
	return true
}

func (s *Server) updateAdminUser(w http.ResponseWriter, r *http.Request, field string, value bool) {
	caller, ok := s.requireSuperAdmin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if caller.ID == id {
		jsonError(w, http.StatusBadRequest, "You cannot change your own access or super admin status")
		return
	}
	updates := map[string]any{field: value}
	if field == "is_blocked" {
		updates["session_version"] = gorm.Expr("session_version + 1")
	}
	accessChanged := errors.New("administrator access changed")
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var locked []models.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id IN ?", []string{caller.ID, id}).Order("id").Find(&locked).Error; err != nil {
			return err
		}
		var actorEnabled, targetFound bool
		for _, user := range locked {
			if user.ID == caller.ID {
				actorEnabled = user.IsSuperAdmin && !user.IsBlocked
			}
			if user.ID == id {
				targetFound = true
			}
		}
		if !actorEnabled {
			return accessChanged
		}
		if !targetFound {
			return gorm.ErrRecordNotFound
		}
		return tx.Model(&models.User{}).Where("id = ?", id).Updates(updates).Error
	})
	if errors.Is(err, accessChanged) {
		jsonError(w, http.StatusForbidden, "Super admin access required")
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(w, http.StatusNotFound, "User not found")
		return
	}
	if err != nil {
		log.Printf("superadmin user update: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to update user")
		return
	}
	log.Printf("superadmin actor=%s target_user=%s field=%s value=%t", caller.ID, id, field, value)
	jsonResponse(w, http.StatusOK, map[string]bool{"updated": true})
}

func (s *Server) SetUserSuperAdmin(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	var req struct {
		IsSuperAdmin *bool `json:"is_super_admin"`
	}
	if !decodeAdminRequest(w, r, &req) {
		return
	}
	if req.IsSuperAdmin == nil {
		jsonError(w, http.StatusBadRequest, "is_super_admin is required")
		return
	}
	s.updateAdminUser(w, r, "is_super_admin", *req.IsSuperAdmin)
}

func (s *Server) SetUserAccess(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	var req struct {
		IsBlocked *bool `json:"is_blocked"`
	}
	if !decodeAdminRequest(w, r, &req) {
		return
	}
	if req.IsBlocked == nil {
		jsonError(w, http.StatusBadRequest, "is_blocked is required")
		return
	}
	s.updateAdminUser(w, r, "is_blocked", *req.IsBlocked)
}
