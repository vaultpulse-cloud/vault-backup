package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/config"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/provider"
	"github.com/kamilczarnecki/cloudbackup/internal/provider/aws"
	"github.com/kamilczarnecki/cloudbackup/internal/provider/azure"
	"github.com/kamilczarnecki/cloudbackup/internal/provider/gcp"
	"gorm.io/gorm"
)

type Server struct {
	db  *gorm.DB
	cfg *config.Config
}

func NewServer(db *gorm.DB, cfg *config.Config) *Server {
	return &Server{
		db:  db,
		cfg: cfg,
	}
}

func (s *Server) getProvider(ctx context.Context, account models.CloudAccount) (provider.CloudBackupProvider, error) {
	switch account.Provider {
	case models.ProviderAWS:
		return aws.NewAWSBackupProvider(ctx, account)
	case models.ProviderAzure:
		return azure.NewAzureBackupProvider(ctx, account)
	case models.ProviderGCP:
		return gcp.NewGCPBackupProvider(account), nil
	default:
		return nil, fmt.Errorf("unsupported provider: %s", account.Provider)
	}
}

// ListAccounts returns all connected cloud accounts for the user's organization.
// Any org role (including Viewer) may list/view accounts.
func (s *Server) ListAccounts(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}

	var accounts []models.CloudAccount
	s.db.Where("org_id = ?", member.OrgID).Find(&accounts)

	// Redact sensitive secrets
	for i := range accounts {
		accounts[i].SecretKey = ""
	}

	jsonResponse(w, http.StatusOK, accounts)
}

// AddAccount registers and verifies a new cloud connection in Postgres.
// Requires Owner, Admin, or Maintainer role (Viewers cannot manage cloud accounts).
func (s *Server) AddAccount(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet. Create or join one first.")
		return
	}

	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your role does not have permission to manage cloud accounts")
		return
	}

	var req models.CloudAccount
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	if req.ID == "" {
		req.ID = fmt.Sprintf("acc-%d", time.Now().UnixNano())
	}
	req.UserID = user.ID
	req.OrgID = member.OrgID
	if req.CreatedAt.IsZero() {
		req.CreatedAt = time.Now()
	}

	// Validate connection with provider (e.g. AWS STS)
	p, err := s.getProvider(r.Context(), req)
	if err != nil {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("Provider error: %v", err))
		return
	}

	accountID, err := p.ValidateConnection(r.Context())
	if err != nil {
		jsonError(w, http.StatusUnauthorized, fmt.Sprintf("Connection validation failed: %v", err))
		return
	}
	req.AccountID = accountID

	if err := s.db.Create(&req).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to save account: %v", err))
		return
	}

	safe := req
	safe.SecretKey = ""
	jsonResponse(w, http.StatusCreated, safe)
}

// DeleteAccount removes an account from Postgres.
// Requires Owner, Admin, or Maintainer role.
func (s *Server) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		jsonError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	id := chi.URLParam(r, "id")

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}

	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your role does not have permission to manage cloud accounts")
		return
	}

	if err := s.db.Where("id = ? AND org_id = ?", id, member.OrgID).Delete(&models.CloudAccount{}).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to delete account")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// ListBackupPlans gets backup plans for an account. Any org role may view.
func (s *Server) ListBackupPlans(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	accountID := chi.URLParam(r, "id")

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}

	var account models.CloudAccount
	if err := s.db.Where("id = ? AND org_id = ?", accountID, member.OrgID).First(&account).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Account not found")
		return
	}

	p, err := s.getProvider(r.Context(), account)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	plans, err := p.ListBackupPlans(r.Context())
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	jsonResponse(w, http.StatusOK, plans)
}

// BackupPlanJobStats summarizes job outcomes/performance for a single plan,
// used to power the "Plan Details" modal chart on the frontend.
type BackupPlanJobStats struct {
	TotalJobs            int        `json:"total_jobs"`
	CompletedJobs        int        `json:"completed_jobs"`
	RunningJobs          int        `json:"running_jobs"`
	FailedJobs           int        `json:"failed_jobs"`
	SuccessRatePercent   float64    `json:"success_rate_percent"`
	TotalBackupSizeBytes int64      `json:"total_backup_size_bytes"`
	AvgDurationSeconds   float64    `json:"avg_duration_seconds,omitempty"`
	LastRunAt            *time.Time `json:"last_run_at,omitempty"`
	LastRunState         string     `json:"last_run_state,omitempty"`
}

// BackupPlanDetail combines a plan's configuration (schedule, retention,
// target vault) with recent job execution statistics and history.
type BackupPlanDetail struct {
	Plan  models.BackupPlan  `json:"plan"`
	Stats BackupPlanJobStats `json:"stats"`
	Jobs  []models.BackupJob `json:"jobs"`
}

// GetBackupPlanDetail retrieves a single plan's full configuration plus
// execution statistics and its most recent job history. Any org role may view.
func (s *Server) GetBackupPlanDetail(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	accountID := chi.URLParam(r, "id")
	planID := chi.URLParam(r, "planId")

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}

	var account models.CloudAccount
	if err := s.db.Where("id = ? AND org_id = ?", accountID, member.OrgID).First(&account).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Account not found")
		return
	}

	p, err := s.getProvider(r.Context(), account)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	plans, err := p.ListBackupPlans(r.Context())
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var plan *models.BackupPlan
	for i := range plans {
		if plans[i].ID == planID {
			plan = &plans[i]
			break
		}
	}
	if plan == nil {
		jsonError(w, http.StatusNotFound, "Backup plan not found")
		return
	}

	allJobs, err := p.ListBackupJobs(r.Context(), "", 200)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var planJobs []models.BackupJob = []models.BackupJob{}
	for _, j := range allJobs {
		if j.BackupPlanID == planID {
			planJobs = append(planJobs, j)
		}
	}

	// Most recent first for the history table/chart.
	sort.Slice(planJobs, func(i, j int) bool {
		return planJobs[i].CreatedAt.After(planJobs[j].CreatedAt)
	})

	stats := BackupPlanJobStats{}
	var durationSum float64
	var durationCount int
	for _, j := range planJobs {
		stats.TotalJobs++
		switch j.State {
		case "COMPLETED":
			stats.CompletedJobs++
		case "RUNNING", "PENDING":
			stats.RunningJobs++
		case "FAILED", "ABORTED", "EXPIRED":
			stats.FailedJobs++
		}
		if j.BackupSizeInBytes != nil {
			stats.TotalBackupSizeBytes += *j.BackupSizeInBytes
		}
		if j.CompletionDate != nil {
			durationSum += j.CompletionDate.Sub(j.CreatedAt).Seconds()
			durationCount++
		}
	}
	if stats.TotalJobs > 0 {
		stats.SuccessRatePercent = (float64(stats.CompletedJobs) / float64(stats.TotalJobs)) * 100
	}
	if durationCount > 0 {
		stats.AvgDurationSeconds = durationSum / float64(durationCount)
	}
	if len(planJobs) > 0 {
		stats.LastRunAt = &planJobs[0].CreatedAt
		stats.LastRunState = planJobs[0].State
	}

	// Cap the returned job history to keep the payload small; the modal only
	// needs a recent trend, not the full account history.
	const maxJobHistory = 25
	if len(planJobs) > maxJobHistory {
		planJobs = planJobs[:maxJobHistory]
	}

	jsonResponse(w, http.StatusOK, BackupPlanDetail{
		Plan:  *plan,
		Stats: stats,
		Jobs:  planJobs,
	})
}

// ListBackupJobs retrieves jobs for an account. Any org role may view.
func (s *Server) ListBackupJobs(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	accountID := chi.URLParam(r, "id")
	state := r.URL.Query().Get("state")

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}

	var account models.CloudAccount
	if err := s.db.Where("id = ? AND org_id = ?", accountID, member.OrgID).First(&account).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Account not found")
		return
	}

	p, err := s.getProvider(r.Context(), account)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	jobs, err := p.ListBackupJobs(r.Context(), state, 20)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	jsonResponse(w, http.StatusOK, jobs)
}

// ListRecoveryPoints retrieves recovery points for a vault. Any org role may view.
func (s *Server) ListRecoveryPoints(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	accountID := chi.URLParam(r, "id")
	vaultName := r.URL.Query().Get("vault")

	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}

	var account models.CloudAccount
	if err := s.db.Where("id = ? AND org_id = ?", accountID, member.OrgID).First(&account).Error; err != nil {
		jsonError(w, http.StatusNotFound, "Account not found")
		return
	}

	// "Default" is the AWS Backup convention for an unnamed vault. Other
	// providers (e.g. Azure) treat an empty vault as "scan them all", so only
	// apply the fallback once we know we're talking to AWS.
	if vaultName == "" && account.Provider == models.ProviderAWS {
		vaultName = "Default"
	}

	p, err := s.getProvider(r.Context(), account)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	points, err := p.ListRecoveryPoints(r.Context(), vaultName)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}

	jsonResponse(w, http.StatusOK, points)
}

func jsonResponse(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func jsonError(w http.ResponseWriter, status int, message string) {
	jsonResponse(w, status, map[string]string{"error": message})
}
