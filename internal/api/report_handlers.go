package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
)

// AccountEstateSummary captures the backup posture of a single connected
// cloud account: how many plans/jobs/recovery points it has, how much data
// it protects, and a derived health status.
type AccountEstateSummary struct {
	AccountID            string     `json:"account_id"`
	AccountName          string     `json:"account_name"`
	Provider             string     `json:"provider"`
	Region               string     `json:"region"`
	CloudAccountID       string     `json:"cloud_account_id,omitempty"`
	PlansCount           int        `json:"plans_count"`
	JobsTotal            int        `json:"jobs_total"`
	JobsCompleted        int        `json:"jobs_completed"`
	JobsRunning          int        `json:"jobs_running"`
	JobsFailed           int        `json:"jobs_failed"`
	RecoveryPointsCount  int        `json:"recovery_points_count"`
	TotalBackupSizeBytes int64      `json:"total_backup_size_bytes"`
	LastBackupAt         *time.Time `json:"last_backup_at,omitempty"`
	HealthStatus         string     `json:"health_status"` // healthy, warning, critical, unknown
	Error                string     `json:"error,omitempty"`
}

// EstateReport is the aggregated multi-cloud backup posture report,
// combining every selected/available account into org-wide totals.
type EstateReport struct {
	GeneratedAt          time.Time              `json:"generated_at"`
	TotalAccounts        int                    `json:"total_accounts"`
	ProviderBreakdown    map[string]int         `json:"provider_breakdown"`
	TotalPlans           int                    `json:"total_plans"`
	TotalJobs            int                    `json:"total_jobs"`
	TotalJobsCompleted   int                    `json:"total_jobs_completed"`
	TotalJobsRunning     int                    `json:"total_jobs_running"`
	TotalJobsFailed      int                    `json:"total_jobs_failed"`
	TotalRecoveryPoints  int                    `json:"total_recovery_points"`
	TotalBackupSizeBytes int64                  `json:"total_backup_size_bytes"`
	HealthyAccounts      int                    `json:"healthy_accounts"`
	WarningAccounts      int                    `json:"warning_accounts"`
	CriticalAccounts     int                    `json:"critical_accounts"`
	OverallHealth        string                 `json:"overall_health"` // healthy, warning, critical, unknown
	Accounts             []AccountEstateSummary `json:"accounts"`
}

// EstateReportFilter narrows the report to specific accounts and/or providers.
// Empty/omitted lists mean "include everything".
type EstateReportFilter struct {
	AccountIDs []string `json:"account_ids,omitempty"`
	Providers  []string `json:"providers,omitempty"`
}

// EstateReport handles both GET (unfiltered, whole estate) and POST
// (filtered by specific account_ids/providers) report generation.
func (s *Server) GenerateEstateReport(w http.ResponseWriter, r *http.Request) {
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

	var filter EstateReportFilter
	if r.Method == http.MethodPost {
		// Body is optional; ignore decode errors on an empty body.
		_ = json.NewDecoder(r.Body).Decode(&filter)
	}

	query := s.db.Where("org_id = ?", member.OrgID)
	if len(filter.AccountIDs) > 0 {
		query = query.Where("id IN ?", filter.AccountIDs)
	}
	if len(filter.Providers) > 0 {
		query = query.Where("provider IN ?", filter.Providers)
	}

	var accounts []models.CloudAccount
	if err := query.Find(&accounts).Error; err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to load cloud accounts")
		return
	}

	if len(accounts) == 0 {
		if len(filter.AccountIDs) > 0 || len(filter.Providers) > 0 {
			jsonError(w, http.StatusBadRequest, "No connected cloud accounts match the selected filters. Adjust your selection and try again.")
		} else {
			jsonError(w, http.StatusBadRequest, "Connect at least one cloud account before generating a report.")
		}
		return
	}

	report := EstateReport{
		GeneratedAt:       time.Now(),
		ProviderBreakdown: map[string]int{},
		Accounts:          []AccountEstateSummary{},
	}

	for _, acc := range accounts {
		summary := s.computeAccountEstateSummary(r, acc)
		report.Accounts = append(report.Accounts, summary)

		report.TotalAccounts++
		report.ProviderBreakdown[string(acc.Provider)]++
		report.TotalPlans += summary.PlansCount
		report.TotalJobs += summary.JobsTotal
		report.TotalJobsCompleted += summary.JobsCompleted
		report.TotalJobsRunning += summary.JobsRunning
		report.TotalJobsFailed += summary.JobsFailed
		report.TotalRecoveryPoints += summary.RecoveryPointsCount
		report.TotalBackupSizeBytes += summary.TotalBackupSizeBytes

		switch summary.HealthStatus {
		case "healthy":
			report.HealthyAccounts++
		case "warning":
			report.WarningAccounts++
		case "critical":
			report.CriticalAccounts++
		}
	}

	// Keep output deterministic for the UI (group by provider, then name).
	sort.Slice(report.Accounts, func(i, j int) bool {
		if report.Accounts[i].Provider != report.Accounts[j].Provider {
			return report.Accounts[i].Provider < report.Accounts[j].Provider
		}
		return report.Accounts[i].AccountName < report.Accounts[j].AccountName
	})

	report.OverallHealth = worstHealth(report)
	jsonResponse(w, http.StatusOK, report)
}

// computeAccountEstateSummary fetches live plan/job/recovery-point data for
// a single account and derives its health status. Provider errors (e.g.
// expired credentials) are captured on the summary rather than failing the
// whole report, so one bad account doesn't block the estate view.
func (s *Server) computeAccountEstateSummary(r *http.Request, acc models.CloudAccount) AccountEstateSummary {
	summary := AccountEstateSummary{
		AccountID:      acc.ID,
		AccountName:    acc.Name,
		Provider:       string(acc.Provider),
		Region:         acc.Region,
		CloudAccountID: acc.AccountID,
		HealthStatus:   "unknown",
	}

	p, err := s.getProvider(r.Context(), acc)
	if err != nil {
		summary.Error = err.Error()
		summary.HealthStatus = "critical"
		return summary
	}

	if plans, err := p.ListBackupPlans(r.Context()); err == nil {
		summary.PlansCount = len(plans)
	} else {
		summary.Error = err.Error()
	}

	if jobs, err := p.ListBackupJobs(r.Context(), "", 100); err == nil {
		summary.JobsTotal = len(jobs)
		var lastBackup *time.Time
		for _, job := range jobs {
			switch job.State {
			case "COMPLETED":
				summary.JobsCompleted++
			case "RUNNING", "PENDING":
				summary.JobsRunning++
			case "FAILED", "ABORTED", "EXPIRED":
				summary.JobsFailed++
			}
			if job.BackupSizeInBytes != nil {
				summary.TotalBackupSizeBytes += *job.BackupSizeInBytes
			}
			ts := job.CreatedAt
			if job.CompletionDate != nil {
				ts = *job.CompletionDate
			}
			if lastBackup == nil || ts.After(*lastBackup) {
				lastBackup = &ts
			}
		}
		summary.LastBackupAt = lastBackup
	} else if summary.Error == "" {
		summary.Error = err.Error()
	}

	// AWS needs a concrete vault name and "Default" is its convention;
	// Azure treats an empty name as "every vault in the subscription".
	vaultName := ""
	if acc.Provider == models.ProviderAWS {
		vaultName = "Default"
	}
	if points, err := p.ListRecoveryPoints(r.Context(), vaultName); err == nil {
		summary.RecoveryPointsCount = len(points)
	}
	// Recovery point errors are non-fatal (vault name may differ); the
	// plans/jobs data above is enough to compute health.

	summary.HealthStatus = deriveHealthStatus(summary)
	return summary
}

// deriveHealthStatus classifies an account's backup posture:
//   - critical: any provider error, or backups exist but failures outweigh
//     successes, or no successful backup within the last 48 hours.
//   - warning: some failed jobs present but successes still dominate.
//   - healthy: no failures and at least one completed backup.
//   - unknown: no plans/jobs data at all (nothing to assess yet).
func deriveHealthStatus(s AccountEstateSummary) string {
	if s.Error != "" {
		return "critical"
	}
	if s.JobsTotal == 0 && s.PlansCount == 0 {
		return "unknown"
	}
	if s.JobsFailed > 0 && s.JobsFailed >= s.JobsCompleted {
		return "critical"
	}
	if s.LastBackupAt != nil && time.Since(*s.LastBackupAt) > 48*time.Hour {
		return "critical"
	}
	if s.JobsFailed > 0 {
		return "warning"
	}
	if s.JobsCompleted > 0 {
		return "healthy"
	}
	return "unknown"
}

// worstHealth rolls up the estate-wide health status using the most severe
// account status present: critical > warning > healthy > unknown.
func worstHealth(report EstateReport) string {
	if report.TotalAccounts == 0 {
		return "unknown"
	}
	if report.CriticalAccounts > 0 {
		return "critical"
	}
	if report.WarningAccounts > 0 {
		return "warning"
	}
	if report.HealthyAccounts > 0 {
		return "healthy"
	}
	return "unknown"
}
