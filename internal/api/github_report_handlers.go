package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
)

func (s *Server) readinessMember(w http.ResponseWriter, r *http.Request) (*models.OrgMember, bool) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		jsonError(w, http.StatusUnauthorized, "Authentication required")
		return nil, false
	}
	member, err := s.findMembership(user.ID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && member.Status != models.MemberStatusActive) {
		jsonError(w, http.StatusForbidden, "An active workspace membership is required")
		return nil, false
	}
	if err != nil {
		log.Printf("Read reporting membership: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to load workspace membership")
		return nil, false
	}
	return member, true
}

func (s *Server) ListGitHubReportRepositories(w http.ResponseWriter, r *http.Request) {
	member, ok := s.readinessMember(w, r)
	if !ok {
		return
	}
	repositories, err := githubbackup.ReadinessRepositories(s.db.WithContext(r.Context()), member.OrgID)
	if err != nil {
		log.Printf("List reporting repositories: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to load reporting repositories")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, http.StatusOK, repositories)
}

func (s *Server) CreateGitHubReadinessReport(w http.ResponseWriter, r *http.Request) {
	member, ok := s.readinessMember(w, r)
	if !ok {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your workspace role cannot generate reports")
		return
	}
	var input struct {
		RepositoryIDs []string `json:"repository_ids"`
		Policy        *struct {
			WindowDays           *int     `json:"window_days"`
			MaxBackupAgeHours    *int     `json:"max_backup_age_hours"`
			MinimumRetentionDays *int     `json:"minimum_retention_days"`
			MinimumSuccessRate   *float64 `json:"minimum_success_rate"`
		} `json:"policy"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid report request")
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		jsonError(w, http.StatusBadRequest, "Only one JSON object is allowed")
		return
	}
	if input.Policy == nil || input.Policy.WindowDays == nil || input.Policy.MaxBackupAgeHours == nil ||
		input.Policy.MinimumRetentionDays == nil || input.Policy.MinimumSuccessRate == nil {
		jsonError(w, http.StatusBadRequest, "All report policy fields are required")
		return
	}
	policy := githubbackup.ReadinessPolicy{
		WindowDays: *input.Policy.WindowDays, MaxBackupAgeHours: *input.Policy.MaxBackupAgeHours,
		MinimumRetentionDays: *input.Policy.MinimumRetentionDays, MinimumSuccessRate: *input.Policy.MinimumSuccessRate,
	}
	if err := policy.Validate(); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(input.RepositoryIDs) == 0 || len(input.RepositoryIDs) > 10000 {
		jsonError(w, http.StatusBadRequest, "Select between 1 and 10000 repositories per report")
		return
	}
	seen := map[string]bool{}
	for _, id := range input.RepositoryIDs {
		if id == "" || len(id) > 64 || seen[id] {
			jsonError(w, http.StatusBadRequest, "Repository IDs must be nonempty, unique and at most 64 characters")
			return
		}
		seen[id] = true
	}
	id := uuid.NewString()
	err := s.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		report, err := githubbackup.GenerateReadiness(tx, member.OrgID, input.RepositoryIDs, policy, time.Now().UTC())
		if err != nil {
			return err
		}
		report.ID = id
		document, err := json.Marshal(report)
		if err != nil {
			return err
		}
		return tx.Create(&models.GitHubReadinessReport{ID: id, OrgID: member.OrgID,
			CreatedByUserID: member.UserID, WorkspaceName: report.WorkspaceName,
			RepositoryCount: len(report.Repositories), Document: string(document), CreatedAt: report.GeneratedAt}).Error
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(w, http.StatusNotFound, "One or more selected repositories do not exist in this workspace")
		return
	}
	if err != nil {
		log.Printf("Generate readiness report: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to generate readiness report")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Server) ListGitHubReadinessReports(w http.ResponseWriter, r *http.Request) {
	member, ok := s.readinessMember(w, r)
	if !ok {
		return
	}
	type savedSummary struct {
		ID              string
		CreatedAt       time.Time
		WorkspaceName   string
		RepositoryCount int
		Counts          string
	}
	var records []savedSummary
	if err := s.db.WithContext(r.Context()).Model(&models.GitHubReadinessReport{}).
		Select("id, created_at, workspace_name, repository_count, document::jsonb -> 'counts' AS counts").
		Where("org_id = ?", member.OrgID).
		Order("created_at DESC, id DESC").Limit(50).Find(&records).Error; err != nil {
		log.Printf("List readiness reports: %v", err)
		jsonError(w, http.StatusInternalServerError, "Failed to load saved reports")
		return
	}
	type summary struct {
		ID              string                       `json:"id"`
		CreatedAt       time.Time                    `json:"created_at"`
		WorkspaceName   string                       `json:"workspace_name"`
		RepositoryCount int                          `json:"repository_count"`
		Counts          githubbackup.ReadinessCounts `json:"counts"`
	}
	summaries := []summary{}
	for _, record := range records {
		var counts githubbackup.ReadinessCounts
		if err := json.Unmarshal([]byte(record.Counts), &counts); err != nil {
			log.Printf("Read saved assessment %s: %v", record.ID, err)
			jsonError(w, http.StatusInternalServerError, "Failed to read saved report")
			return
		}
		summaries = append(summaries, summary{record.ID, record.CreatedAt, record.WorkspaceName, record.RepositoryCount, counts})
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, http.StatusOK, summaries)
}

func (s *Server) savedReadinessReport(w http.ResponseWriter, r *http.Request) (*githubbackup.ReadinessAssessment, bool) {
	member, ok := s.readinessMember(w, r)
	if !ok {
		return nil, false
	}
	var record models.GitHubReadinessReport
	if err := s.db.WithContext(r.Context()).Where("id = ? AND org_id = ?", chi.URLParam(r, "id"), member.OrgID).First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(w, http.StatusNotFound, "Report not found")
		} else {
			log.Printf("Load saved readiness report: %v", err)
			jsonError(w, http.StatusInternalServerError, "Failed to load saved report")
		}
		return nil, false
	}
	var document githubbackup.ReadinessAssessment
	if err := json.Unmarshal([]byte(record.Document), &document); err != nil {
		log.Printf("Read saved assessment %s: %v", record.ID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to read saved report")
		return nil, false
	}
	return &document, true
}

func (s *Server) GetGitHubReadinessReport(w http.ResponseWriter, r *http.Request) {
	report, ok := s.savedReadinessReport(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, http.StatusOK, report)
}

func (s *Server) DownloadGitHubReadinessReport(w http.ResponseWriter, r *http.Request) {
	report, ok := s.savedReadinessReport(w, r)
	if !ok {
		return
	}
	document, err := githubbackup.ReadinessPDF(report)
	if err != nil {
		log.Printf("Render readiness PDF %s: %v", report.ID, err)
		jsonError(w, http.StatusInternalServerError, "Failed to render report PDF")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="vaultpulse-readiness-`+report.ID+`.pdf"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(document); err != nil {
		log.Printf("Write readiness PDF %s: %v", report.ID, err)
	}
}
