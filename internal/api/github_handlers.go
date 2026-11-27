package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/githubapp"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const githubInstallStateLifetime = 10 * time.Minute

func (s *Server) StartGitHubInstallation(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub integrations")
		return
	}
	if s.cfg.GitHubAppSlug == "" || s.cfg.GitHubAppID == "" || s.cfg.GitHubAppPrivateKey == "" {
		jsonError(w, http.StatusServiceUnavailable, "GitHub App integration is not configured")
		return
	}

	stateBytes := make([]byte, 32)
	if _, err := rand.Read(stateBytes); err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to generate GitHub installation state")
		return
	}
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	installState := models.GitHubInstallState{
		State:     state,
		OrgID:     member.OrgID,
		UserID:    user.ID,
		ExpiresAt: time.Now().Add(githubInstallStateLifetime),
	}
	if err := s.db.Where("expires_at <= ?", time.Now()).Delete(&models.GitHubInstallState{}).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to prepare GitHub App installation")
		return
	}
	if err := s.db.Create(&installState).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to start GitHub App installation")
		return
	}

	installURL, err := githubapp.InstallationURL(s.cfg.GitHubAppSlug, state)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to create GitHub App installation URL")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"url": installURL})
}

func (s *Server) CompleteGitHubInstallation(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	installationID, parseErr := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	setupAction := r.URL.Query().Get("setup_action")
	if state == "" || parseErr != nil || installationID <= 0 || (setupAction != "install" && setupAction != "update") {
		s.redirectGitHubInstallation(w, r, "error")
		return
	}

	var installState models.GitHubInstallState
	err := s.db.Transaction(func(tx *gorm.DB) error {
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("state = ? AND expires_at > ?", state, time.Now()).
			First(&installState).Error
		if err != nil {
			return err
		}
		return tx.Delete(&installState).Error
	})
	if err != nil {
		s.redirectGitHubInstallation(w, r, "error")
		return
	}

	var installingUser models.User
	if err := s.db.First(&installingUser, "id = ?", installState.UserID).Error; err != nil || installingUser.IsBlocked {
		log.Printf("GitHub installation callback rejected: installer unavailable or blocked")
		s.redirectGitHubInstallation(w, r, "error")
		return
	}

	client, err := githubapp.NewClient(s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	if err != nil {
		log.Printf("GitHub App is misconfigured during installation callback: %v", err)
		s.redirectGitHubInstallation(w, r, "error")
		return
	}
	installation, err := client.GetInstallation(r.Context(), installationID)
	if err != nil {
		log.Printf("Failed to verify GitHub installation %d: %v", installationID, err)
		s.redirectGitHubInstallation(w, r, "error")
		return
	}

	err = s.db.Transaction(func(tx *gorm.DB) error {
		var existing models.GitHubInstallation
		err := tx.Where("installation_id = ?", installationID).First(&existing).Error
		if err == nil && existing.OrgID != installState.OrgID {
			return fmt.Errorf("GitHub installation is already linked to another Vault Backup organization")
		}
		if err != nil && err != gorm.ErrRecordNotFound {
			return err
		}

		if err == gorm.ErrRecordNotFound {
			existing = models.GitHubInstallation{
				ID:                uuid.NewString(),
				OrgID:             installState.OrgID,
				InstalledByUserID: installState.UserID,
				InstallationID:    installation.ID,
				GitHubAccountID:   installation.Account.ID,
				AccountLogin:      installation.Account.Login,
				AccountType:       installation.Account.Type,
				Status:            "active",
			}
			return tx.Create(&existing).Error
		}

		return tx.Model(&existing).Updates(map[string]any{
			"account_login":      installation.Account.Login,
			"account_type":       installation.Account.Type,
			"git_hub_account_id": installation.Account.ID,
			"status":             "active",
		}).Error
	})
	if err != nil {
		log.Printf("Failed to link GitHub installation %d to Vault Backup org %s: %v", installationID, installState.OrgID, err)
		s.redirectGitHubInstallation(w, r, "error")
		return
	}
	var linked models.GitHubInstallation
	if err := s.db.Where("installation_id = ?", installationID).First(&linked).Error; err != nil {
		log.Printf("Failed to load linked GitHub installation %d: %v", installationID, err)
		s.redirectGitHubInstallation(w, r, "error")
		return
	}
	if err := githubbackup.RequireEntitled(s.db, &linked); err != nil {
		log.Printf("GitHub installation %d is unavailable: %v", installationID, err)
		s.redirectGitHubInstallation(w, r, "error")
		return
	}
	s.redirectGitHubInstallation(w, r, "success")
}

func (s *Server) redirectGitHubInstallation(w http.ResponseWriter, r *http.Request, result string) {
	frontendURL, err := url.Parse(strings.TrimRight(s.cfg.FrontendURL, "/"))
	if err != nil || frontendURL.Scheme == "" || frontendURL.Host == "" {
		http.Error(w, "GitHub installation callback could not redirect to the application", http.StatusInternalServerError)
		return
	}
	frontendURL.Path = "/dashboard/"
	frontendURL.RawQuery = url.Values{"github_install": []string{result}}.Encode()
	http.Redirect(w, r, frontendURL.String(), http.StatusSeeOther)
}

func (s *Server) ListGitHubInstallations(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}
	installations := []models.GitHubInstallation{}
	if err := s.db.Where("org_id = ?", member.OrgID).Order("created_at DESC").Find(&installations).Error; err != nil {
		log.Printf("Failed to load GitHub installations for org %s: %v", member.OrgID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load GitHub installations")
		return
	}
	entitled, _, err := githubbackup.OrgPlan(s.db, member.OrgID)
	if err != nil {
		log.Printf("Failed to evaluate GitHub plan limits for org %s: %v", member.OrgID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load GitHub installations")
		return
	}
	type installationView struct {
		models.GitHubInstallation
		PlanPaused bool `json:"plan_paused"`
	}
	views := make([]installationView, 0, len(installations))
	for _, installation := range installations {
		views = append(views, installationView{
			GitHubInstallation: installation,
			PlanPaused:         installation.Status == "active" && !entitled[installation.ID],
		})
	}
	jsonResponse(w, http.StatusOK, views)
}

// GetGitHubPlan reports the plan's GitHub account allowance and current usage.
func (s *Server) GetGitHubPlan(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}
	_, usage, err := githubbackup.OrgPlan(s.db, member.OrgID)
	if err != nil {
		log.Printf("Failed to evaluate GitHub plan limits for org %s: %v", member.OrgID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load plan limits")
		return
	}
	jsonResponse(w, http.StatusOK, usage)
}

// requireGitHubPlan rejects work on a connection that is over the plan's
// GitHub account allowance.
func (s *Server) requireGitHubPlan(w http.ResponseWriter, installation *models.GitHubInstallation) bool {
	err := githubbackup.RequireEntitled(s.db, installation)
	if err == nil {
		return true
	}
	if errors.Is(err, githubbackup.ErrPlanLimit) {
		jsonError(w, http.StatusForbidden, err.Error())
		return false
	}
	log.Printf("Failed to evaluate GitHub plan limits for installation %d: %v", installation.InstallationID, err)
	jsonError(w, http.StatusInternalServerError, "Failed to check plan limits")
	return false
}

func (s *Server) GetGitHubOverview(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}
	overview, err := githubbackup.BuildOverview(s.db, member.OrgID, time.Now())
	if err != nil {
		log.Printf("Failed to build GitHub overview for org %s: %v", member.OrgID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load the backup overview")
		return
	}
	jsonResponse(w, http.StatusOK, overview)
}

func (s *Server) ListGitHubRepositories(w http.ResponseWriter, r *http.Request) {
	installation, _, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if installation.Status != "active" {
		jsonError(w, http.StatusConflict, "This GitHub App installation is not active")
		return
	}
	client, err := githubapp.NewClient(s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	if err != nil {
		jsonError(w, http.StatusServiceUnavailable, "GitHub App integration is not configured")
		return
	}
	repositories, err := client.ListRepositories(r.Context(), installation.InstallationID)
	if err != nil {
		log.Printf("Failed to list repositories for GitHub installation %d: %v", installation.InstallationID, err)
		if githubapp.IsInstallationGone(err) {
			if updateErr := s.db.Model(installation).Update("status", "removed").Error; updateErr != nil {
				log.Printf("Failed to mark GitHub installation %d removed: %v", installation.InstallationID, updateErr)
			}
			jsonError(w, http.StatusGone, "The GitHub App is no longer installed on this account. Install it again to continue.")
			return
		}
		jsonError(w, http.StatusBadGateway, "Failed to list repositories from GitHub")
		return
	}

	err = githubbackup.SyncRepositories(s.db, installation.ID, repositories)
	if err != nil {
		log.Printf("Failed to sync repositories for GitHub installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to update the repository inventory")
		return
	}

	records := []models.GitHubRepository{}
	if err := s.db.Where("installation_id = ? AND available = ?", installation.ID, true).
		Order("full_name ASC").Find(&records).Error; err != nil {
		log.Printf("Failed to read repository inventory for GitHub installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load repository inventory")
		return
	}
	s.respondGitHubRepositories(w, installation, records)
}

func (s *Server) UpdateGitHubRepositorySelection(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub backups")
		return
	}
	var request struct {
		RepositoryIDs []int64 `json:"repository_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid repository selection")
		return
	}
	if len(request.RepositoryIDs) > 5000 {
		jsonError(w, http.StatusBadRequest, "Select no more than 5,000 repositories at a time")
		return
	}
	selected := make(map[int64]struct{}, len(request.RepositoryIDs))
	for _, id := range request.RepositoryIDs {
		if id <= 0 {
			jsonError(w, http.StatusBadRequest, "Repository IDs must be positive")
			return
		}
		selected[id] = struct{}{}
	}
	if len(selected) != len(request.RepositoryIDs) {
		jsonError(w, http.StatusBadRequest, "Repository IDs must not contain duplicates")
		return
	}
	var count int64
	if len(selected) > 0 {
		ids := make([]int64, 0, len(selected))
		for id := range selected {
			ids = append(ids, id)
		}
		if err := s.db.Model(&models.GitHubRepository{}).
			Where("installation_id = ? AND available = ? AND git_hub_repo_id IN ?", installation.ID, true, ids).
			Count(&count).Error; err != nil {
			jsonError(w, http.StatusInternalServerError, "Failed to validate selected repositories")
			return
		}
		if count != int64(len(selected)) {
			jsonError(w, http.StatusBadRequest, "Selection contains a repository that is not available in this installation")
			return
		}
	}

	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := githubbackup.ValidateRepositorySelection(tx, member.OrgID, installation.ID, len(selected)); err != nil {
			return err
		}
		if err := tx.Model(&models.GitHubRepository{}).
			Where("installation_id = ?", installation.ID).
			Updates(map[string]any{"backup_enabled": false, "next_backup_at": nil}).Error; err != nil {
			return err
		}
		if len(selected) == 0 {
			return nil
		}
		ids := make([]int64, 0, len(selected))
		for id := range selected {
			ids = append(ids, id)
		}
		return tx.Model(&models.GitHubRepository{}).
			Where("installation_id = ? AND available = ? AND git_hub_repo_id IN ?", installation.ID, true, ids).
			Updates(map[string]any{"backup_enabled": true, "next_backup_at": time.Now().UTC()}).Error
	})
	if err != nil {
		log.Printf("Failed to save GitHub repository selection for installation %d: %v", installation.InstallationID, err)
		if errors.Is(err, githubbackup.ErrRepositoryLimit) {
			jsonError(w, http.StatusForbidden, err.Error())
			return
		}
		jsonError(w, http.StatusInternalServerError, "Failed to save repository selection")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]int{"selected": len(selected)})
}

func (s *Server) GetGitHubStorageDestination(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub backup storage")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	destination, err := service.GetOrCreateDestination(member.OrgID, installation.ID)
	if err != nil {
		log.Printf("Failed to load GitHub storage destination for installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load GitHub backup storage")
		return
	}
	response := githubbackup.DestinationResponse(destination)
	if response.Provider == "s3" {
		principal, err := githubbackup.TrustedPrincipalARN(r.Context(), s.cfg.AWSPrincipalARN)
		if err != nil {
			log.Printf("Failed to resolve Vault Backup AWS principal: %v", err)
		}
		response.TrustedPrincipalARN = principal
	}
	jsonResponse(w, http.StatusOK, response)
}

func (s *Server) SaveGitHubStorageDestination(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub backup storage")
		return
	}
	var input githubbackup.DestinationInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid backup storage destination configuration")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	destination, err := service.GetOrCreateDestination(member.OrgID, installation.ID)
	if err != nil {
		log.Printf("Failed to load GitHub storage destination for installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load GitHub backup storage")
		return
	}
	if err := service.SaveDestination(r.Context(), destination, input); err != nil {
		log.Printf("Failed to save GitHub storage destination for installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, githubbackup.DestinationResponse(destination))
}

func (s *Server) TestGitHubStorageDestination(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub backup storage")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	message, err := service.ValidateInstallation(r.Context(), member.OrgID, installation.ID)
	if err != nil {
		log.Printf("GitHub storage connection test failed for installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"message": message})
}

func (s *Server) EnqueueGitHubBackup(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot run GitHub backups")
		return
	}
	if installation.Status != "active" {
		jsonError(w, http.StatusConflict, "This GitHub App installation is not active")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	run, err := service.EnqueueBackup(member.OrgID, installation.ID, chi.URLParam(r, "repositoryID"))
	if err != nil {
		log.Printf("Failed to queue GitHub backup for installation %d: %v", installation.InstallationID, err)
		switch {
		case errors.Is(err, githubbackup.ErrRepositoryLimit):
			jsonError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, gorm.ErrRecordNotFound):
			jsonError(w, http.StatusNotFound, "Repository must be selected and available before starting a backup")
		case errors.Is(err, githubbackup.ErrDestinationNotConfigured), errors.Is(err, githubbackup.ErrBackupAlreadyActive):
			jsonError(w, http.StatusConflict, err.Error())
		default:
			jsonError(w, http.StatusInternalServerError, "Failed to queue GitHub backup")
		}
		return
	}
	jsonResponse(w, http.StatusAccepted, run)
}

func (s *Server) ListGitHubBackupRuns(w http.ResponseWriter, r *http.Request) {
	installation, _, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	limit := 50
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		var err error
		limit, err = strconv.Atoi(rawLimit)
		if err != nil || limit < 1 || limit > 100 {
			jsonError(w, http.StatusBadRequest, "Limit must be between 1 and 100")
			return
		}
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	runs, err := service.ListRuns(installation.OrgID, installation.ID, limit)
	if err != nil {
		log.Printf("Failed to list GitHub backup runs for installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load GitHub backup history")
		return
	}
	jsonResponse(w, http.StatusOK, runs)
}

func (s *Server) EnqueueGitHubRestore(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot restore GitHub repositories")
		return
	}
	if installation.Status != "active" {
		jsonError(w, http.StatusConflict, "This GitHub App installation is not active")
		return
	}
	var request struct {
		TargetRepositoryID string `json:"target_repository_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil || request.TargetRepositoryID == "" {
		jsonError(w, http.StatusBadRequest, "A target repository is required")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	restore, err := service.EnqueueRestore(member.OrgID, installation.ID, chi.URLParam(r, "backupRunID"), request.TargetRepositoryID)
	if err != nil {
		log.Printf("Failed to queue GitHub restore for installation %d: %v", installation.InstallationID, err)
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			jsonError(w, http.StatusNotFound, "Completed backup or target repository was not found in this workspace")
		case errors.Is(err, githubbackup.ErrPlanLimit):
			jsonError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, githubbackup.ErrRestoreAlreadyActive), errors.Is(err, githubbackup.ErrRestoreTargetNotEmpty):
			jsonError(w, http.StatusConflict, err.Error())
		case errors.Is(err, githubbackup.ErrDestinationNotConfigured):
			jsonError(w, http.StatusConflict, err.Error())
		default:
			jsonError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	jsonResponse(w, http.StatusAccepted, restore)
}

// RestoreGitHubToNewRepository creates an empty repository on the installation
// account and queues a restore of the chosen backup into it.
func (s *Server) RestoreGitHubToNewRepository(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !s.requireGitHubPlan(w, installation) {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot restore GitHub repositories")
		return
	}
	if installation.Status != "active" {
		jsonError(w, http.StatusConflict, "This GitHub App installation is not active")
		return
	}
	var request struct {
		Name                 string `json:"name"`
		Private              bool   `json:"private"`
		TargetInstallationID string `json:"target_installation_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil || strings.TrimSpace(request.Name) == "" {
		jsonError(w, http.StatusBadRequest, "A repository name is required")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	backupRunID := chi.URLParam(r, "backupRunID")
	repository, err := service.CreateRestoreTarget(r.Context(), member.OrgID, installation.ID, backupRunID, request.Name, request.Private, request.TargetInstallationID)
	if err != nil {
		log.Printf("Failed to create GitHub restore target for installation %d: %v", installation.InstallationID, err)
		var apiErr *githubapp.APIError
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			jsonError(w, http.StatusNotFound, "Completed backup or destination account was not found in this workspace")
		case errors.Is(err, githubbackup.ErrPlanLimit):
			jsonError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, githubbackup.ErrDestinationNotConfigured):
			jsonError(w, http.StatusConflict, err.Error())
		case errors.Is(err, githubapp.ErrMissingAdministrationWrite):
			jsonError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, githubapp.ErrPersonalRepositoryCreation):
			jsonError(w, http.StatusConflict, err.Error())
		case errors.Is(err, githubbackup.ErrRepositoryNotAccessible):
			jsonError(w, http.StatusConflict, err.Error())
		case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity:
			message := "GitHub rejected the repository"
			if apiErr.Message != "" {
				message += ": " + apiErr.Message
			}
			jsonError(w, http.StatusConflict, message)
		case errors.As(err, &apiErr):
			jsonError(w, http.StatusBadGateway, "GitHub could not create the repository: "+apiErr.Error())
		default:
			jsonError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	restore, err := service.EnqueueRestore(member.OrgID, installation.ID, backupRunID, repository.ID)
	if err != nil {
		log.Printf("Created %s but failed to queue GitHub restore for installation %d: %v", repository.FullName, installation.InstallationID, err)
		jsonError(w, http.StatusConflict, "Created "+repository.FullName+" but could not queue the restore: "+err.Error())
		return
	}
	jsonResponse(w, http.StatusAccepted, map[string]any{"repository": repository, "restore": restore})
}

func (s *Server) ListGitHubRestoreRuns(w http.ResponseWriter, r *http.Request) {
	installation, _, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	limit := 50
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		var err error
		limit, err = strconv.Atoi(rawLimit)
		if err != nil || limit < 1 || limit > 100 {
			jsonError(w, http.StatusBadRequest, "Limit must be between 1 and 100")
			return
		}
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	restores, err := service.ListRestores(installation.OrgID, installation.ID, limit)
	if err != nil {
		log.Printf("Failed to list GitHub restore runs for installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load GitHub restore history")
		return
	}
	jsonResponse(w, http.StatusOK, restores)
}

func (s *Server) findGitHubInstallation(w http.ResponseWriter, r *http.Request) (*models.GitHubInstallation, *models.OrgMember, bool) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return nil, nil, false
	}
	var installation models.GitHubInstallation
	if err := s.db.Where("id = ? AND org_id = ?", chi.URLParam(r, "id"), member.OrgID).
		First(&installation).Error; err != nil {
		jsonError(w, http.StatusNotFound, "GitHub installation not found")
		return nil, nil, false
	}
	return &installation, member, true
}

func (s *Server) GitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if s.cfg.GitHubWebhookSecret == "" {
		jsonError(w, http.StatusServiceUnavailable, "GitHub webhook is not configured")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "Webhook payload is too large or invalid")
		return
	}
	if !githubapp.VerifyWebhookSignature(s.cfg.GitHubWebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		jsonError(w, http.StatusUnauthorized, "Invalid GitHub webhook signature")
		return
	}

	var event struct {
		Action       string `json:"action"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid GitHub webhook payload")
		return
	}

	var status string
	switch r.Header.Get("X-GitHub-Event") + ":" + event.Action {
	case "installation:deleted":
		status = "removed"
	case "installation:suspend":
		status = "suspended"
	case "installation:unsuspend":
		status = "active"
	default:
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if event.Installation.ID <= 0 {
		jsonError(w, http.StatusBadRequest, "Webhook installation ID is missing")
		return
	}
	if err := s.db.Model(&models.GitHubInstallation{}).
		Where("installation_id = ?", event.Installation.ID).
		Update("status", status).Error; err != nil {
		log.Printf("Failed to update GitHub installation %d from webhook: %v", event.Installation.ID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to update GitHub installation status")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) RemoveGitHubInstallation(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot remove GitHub connections")
		return
	}
	if err := githubbackup.RemoveInstallation(s.db, member.OrgID, installation.ID); err != nil {
		log.Printf("Failed to remove GitHub installation %d: %v", installation.InstallationID, err)
		if errors.Is(err, githubbackup.ErrInstallationBusy) {
			jsonError(w, http.StatusConflict, err.Error())
			return
		}
		jsonError(w, http.StatusInternalServerError, "Failed to remove GitHub connection")
		return
	}

	message := "GitHub connection removed and the App was uninstalled. Existing backups in your storage were not deleted."
	if installation.Status != "removed" {
		client, err := githubapp.NewClient(s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
		if err == nil {
			err = client.DeleteInstallation(r.Context(), installation.InstallationID)
		}
		if err != nil {
			log.Printf("Removed GitHub installation %d from Vault Backup but could not uninstall it on GitHub: %v", installation.InstallationID, err)
			message = "GitHub connection removed from Vault Backup, but the App could not be uninstalled on GitHub. Uninstall it from your GitHub settings under Applications. Existing backups in your storage were not deleted."
		}
	} else {
		message = "GitHub connection removed. Existing backups in your storage were not deleted."
	}
	jsonResponse(w, http.StatusOK, map[string]string{"message": message})
}

// ListSelectedGitHubRepositories returns the repositories already chosen for
// backup from the Vault Backup inventory, without calling GitHub, so the
// dashboard can show protected repositories immediately.
func (s *Server) ListSelectedGitHubRepositories(w http.ResponseWriter, r *http.Request) {
	installation, _, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	records := []models.GitHubRepository{}
	if err := s.db.Where("installation_id = ? AND backup_enabled = ? AND available = ?", installation.ID, true, true).
		Order("full_name ASC").Find(&records).Error; err != nil {
		log.Printf("Failed to read selected repositories for GitHub installation %d: %v", installation.InstallationID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to load selected repositories")
		return
	}
	s.respondGitHubRepositories(w, installation, records)
}

func (s *Server) respondGitHubRepositories(w http.ResponseWriter, installation *models.GitHubInstallation, records []models.GitHubRepository) {
	allowed, err := githubbackup.RepositoryPlan(s.db, installation.OrgID)
	if err != nil {
		log.Printf("Failed to evaluate repository limits: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to load repository plan limits")
		return
	}
	type repositoryResponse struct {
		models.GitHubRepository
		RepositoryPlanPaused bool `json:"repository_plan_paused"`
	}
	response := make([]repositoryResponse, 0, len(records))
	for _, repository := range records {
		response = append(response, repositoryResponse{repository, repository.BackupEnabled && !allowed[repository.ID]})
	}
	jsonResponse(w, http.StatusOK, response)
}
