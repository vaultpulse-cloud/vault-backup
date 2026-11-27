package githubbackup

import (
	"fmt"
	"math"
	"time"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
)

const ReadinessDisclaimer = "This is a GitHub backup readiness assessment based on recorded evidence, not ISO/IEC 27001 certification, a SOC 2 audit report, or an assurance opinion. Policy thresholds are customer-selected targets, not universal requirements of either framework."

type ReadinessPolicy struct {
	WindowDays           int     `json:"window_days"`
	MaxBackupAgeHours    int     `json:"max_backup_age_hours"`
	MinimumRetentionDays int     `json:"minimum_retention_days"`
	MinimumSuccessRate   float64 `json:"minimum_success_rate"`
}

func (policy ReadinessPolicy) Validate() error {
	if policy.WindowDays != 7 && policy.WindowDays != 30 && policy.WindowDays != 90 {
		return fmt.Errorf("reporting period must be 7, 30 or 90 days")
	}
	if policy.MaxBackupAgeHours < 1 || policy.MaxBackupAgeHours > 8760 {
		return fmt.Errorf("maximum backup age must be between 1 and 8760 hours")
	}
	if policy.MinimumRetentionDays < 1 || policy.MinimumRetentionDays > 3650 {
		return fmt.Errorf("minimum retention must be between 1 and 3650 days")
	}
	if math.IsNaN(policy.MinimumSuccessRate) || math.IsInf(policy.MinimumSuccessRate, 0) || policy.MinimumSuccessRate < 0 || policy.MinimumSuccessRate > 100 {
		return fmt.Errorf("minimum success rate must be between 0 and 100 percent")
	}
	return nil
}

type ReadinessRepositoryOption struct {
	ID             string `json:"id"`
	FullName       string `json:"full_name"`
	BackupEnabled  bool   `json:"backup_enabled"`
	Available      bool   `json:"available"`
	InstallationID string `json:"installation_id"`
	AccountLogin   string `json:"account_login"`
	Status         string `json:"status"`
}

func ReadinessRepositories(db *gorm.DB, orgID string) ([]ReadinessRepositoryOption, error) {
	repositories := []ReadinessRepositoryOption{}
	err := db.Model(&models.GitHubRepository{}).
		Select("git_hub_repositories.id, git_hub_repositories.full_name, git_hub_repositories.backup_enabled, git_hub_repositories.available, git_hub_repositories.installation_id, i.account_login, i.status").
		Joins("JOIN git_hub_installations i ON i.id = git_hub_repositories.installation_id").
		Where("i.org_id = ?", orgID).Order("git_hub_repositories.full_name, git_hub_repositories.id").Scan(&repositories).Error
	return repositories, err
}

type ReadinessCheck struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Status         string   `json:"status"`
	Evidence       string   `json:"evidence"`
	Recommendation string   `json:"recommendation"`
	Frameworks     []string `json:"frameworks"`
}

type ReadinessRepository struct {
	ID           string           `json:"id"`
	FullName     string           `json:"full_name"`
	AccountLogin string           `json:"account_login"`
	Checks       []ReadinessCheck `json:"checks"`
}

type ReadinessCounts struct {
	MeetsPolicy    int `json:"meets_policy"`
	NeedsAttention int `json:"needs_attention"`
	NotVerified    int `json:"not_verified"`
	NotApplicable  int `json:"not_applicable"`
}

type ReadinessAssessment struct {
	ID            string                `json:"id"`
	Version       int                   `json:"version"`
	WorkspaceName string                `json:"workspace_name"`
	GeneratedAt   time.Time             `json:"generated_at"`
	PeriodStart   time.Time             `json:"period_start"`
	Policy        ReadinessPolicy       `json:"policy"`
	Disclaimer    string                `json:"disclaimer"`
	Limitations   []string              `json:"limitations"`
	Counts        ReadinessCounts       `json:"counts"`
	Repositories  []ReadinessRepository `json:"repositories"`
}

type readinessBackupEvidence struct {
	RepositoryID  string
	LastSuccessAt *time.Time
	Succeeded     int64
	Failed        int64
	InProgress    int64
	Unusable      int64
}

type readinessStorageEvidence struct {
	Provider             string
	AzureAccount         string
	AzureContainer       string
	AzureTenantID        string
	AzureClientID        string
	HasAzureClientSecret bool
	InstallationID       string
	Bucket               string
	Region               string
	AuthType             string
	RoleARN              string
	HasAccessKeys        bool
	RetentionDays        int
	LastTestAt           *time.Time
	LastTestPassed       *bool
}

// GenerateReadiness evaluates a point-in-time database view without calling
// GitHub/AWS or storing any credential, raw error message, or repository content.
func GenerateReadiness(db *gorm.DB, orgID string, ids []string, policy ReadinessPolicy, now time.Time) (*ReadinessAssessment, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("select at least one repository")
	}
	unique := map[string]bool{}
	for _, id := range ids {
		if id == "" || unique[id] {
			return nil, fmt.Errorf("repository IDs must be nonempty and unique")
		}
		unique[id] = true
	}
	var org models.Organization
	if err := db.First(&org, "id = ?", orgID).Error; err != nil {
		return nil, err
	}
	options := []ReadinessRepositoryOption{}
	if err := db.Model(&models.GitHubRepository{}).
		Select("git_hub_repositories.id, git_hub_repositories.full_name, git_hub_repositories.backup_enabled, git_hub_repositories.available, git_hub_repositories.installation_id, i.account_login, i.status").
		Joins("JOIN git_hub_installations i ON i.id = git_hub_repositories.installation_id").
		Where("i.org_id = ? AND git_hub_repositories.id IN ?", orgID, ids).
		Order("git_hub_repositories.full_name, git_hub_repositories.id").Scan(&options).Error; err != nil {
		return nil, err
	}
	if len(options) != len(ids) {
		return nil, gorm.ErrRecordNotFound
	}
	now = now.UTC()
	start := now.AddDate(0, 0, -policy.WindowDays)
	report := &ReadinessAssessment{
		Version: 1, WorkspaceName: org.Name, GeneratedAt: now, PeriodStart: start,
		Policy: policy, Disclaimer: ReadinessDisclaimer, Repositories: []ReadinessRepository{},
		Limitations: []string{
			"Scope is the repositories explicitly selected for this assessment, not the entire organization or every GitHub feature.",
			"Evidence comes from Vault Backup database records and cached GitHub inventory. This assessment does not query GitHub or inspect live storage objects.",
			"Completed snapshot records and object keys do not prove archive availability, integrity, or usable recovered content.",
			"Retention is a configuration check only. Historical job counts reflect retained records and cannot establish complete operation throughout a SOC 2 Type II audit period.",
			"Successful restore jobs do not prove restored content or an application was verified. Recovery validation remains not verified.",
			"Storage connection tests check permissions at a recorded point in time, not continuous access, bucket security, encryption configuration, immutability, or IAM least privilege.",
			"Branch protections, rulesets, organization governance, security policies and organizational controls are not assessed in this version.",
			"Framework references are indicative evidence areas only and require review against your audit scope, risk assessment, and applicable requirements.",
		},
	}
	allowed, err := RepositoryPlan(db, orgID)
	if err != nil {
		return nil, err
	}
	installationIDs := []string{}
	seen := map[string]bool{}
	for _, option := range options {
		if !seen[option.InstallationID] {
			installationIDs = append(installationIDs, option.InstallationID)
			seen[option.InstallationID] = true
		}
	}
	var storage []readinessStorageEvidence
	if err := db.Model(&models.GitHubStorageDestination{}).
		Select("installation_id, provider, azure_account, azure_container, azure_tenant_id, azure_client_id, (COALESCE(azure_client_secret, '') <> '') AS has_azure_client_secret, bucket, region, auth_type, role_arn, (COALESCE(access_key_id, '') <> '' AND COALESCE(secret_access_key, '') <> '') AS has_access_keys, retention_days, last_test_at, last_test_passed").
		Where("org_id = ? AND installation_id IN ?", orgID, installationIDs).Scan(&storage).Error; err != nil {
		return nil, err
	}
	storageByID := map[string]readinessStorageEvidence{}
	for _, destination := range storage {
		storageByID[destination.InstallationID] = destination
	}
	var stats []readinessBackupEvidence
	if err := db.Model(&models.GitHubBackupRun{}).
		Select(`repository_id,
			MAX(completed_at) FILTER (WHERE status = 'completed' AND s3_key <> '' AND completed_at <= ?) AS last_success_at,
			COUNT(*) FILTER (WHERE status = 'completed' AND s3_key <> '' AND completed_at >= ? AND completed_at <= ?) AS succeeded,
			COUNT(*) FILTER (WHERE status = 'failed' AND completed_at >= ? AND completed_at <= ?) AS failed,
			COUNT(*) FILTER (WHERE status IN ('pending', 'running') AND created_at >= ? AND created_at <= ?) AS in_progress,
			COUNT(*) FILTER (WHERE status IN ('completed', 'failed') AND (completed_at IS NULL OR completed_at > ? OR (status = 'completed' AND s3_key = '')) AND ((completed_at >= ? AND completed_at <= ?) OR (created_at >= ? AND created_at <= ?))) AS unusable`,
			now, start, now, start, now, start, now, now, start, now, start, now).
		Where("repository_id IN ?", ids).Group("repository_id").Scan(&stats).Error; err != nil {
		return nil, err
	}
	statsByID := map[string]readinessBackupEvidence{}
	for _, stat := range stats {
		statsByID[stat.RepositoryID] = stat
	}
	var restores []struct {
		RepositoryID string
		Completed    int64
		Failed       int64
	}
	if err := db.Model(&models.GitHubRestoreRun{}).
		Select("b.repository_id, COUNT(*) FILTER (WHERE git_hub_restore_runs.status = 'completed') AS completed, COUNT(*) FILTER (WHERE git_hub_restore_runs.status = 'failed') AS failed").
		Joins("JOIN git_hub_backup_runs b ON b.id = git_hub_restore_runs.backup_run_id").
		Where("b.repository_id IN ? AND git_hub_restore_runs.completed_at >= ? AND git_hub_restore_runs.completed_at <= ?", ids, start, now).
		Group("b.repository_id").Scan(&restores).Error; err != nil {
		return nil, err
	}
	restoreByID := map[string]struct{ completed, failed int64 }{}
	for _, restore := range restores {
		restoreByID[restore.RepositoryID] = struct{ completed, failed int64 }{restore.Completed, restore.Failed}
	}
	backupMapping := []string{"ISO/IEC 27001:2022 Annex A 8.13 (indicative)", "SOC 2 Availability A1.2 (when in scope; indicative)"}
	restoreMapping := []string{"ISO/IEC 27001:2022 Annex A 8.13 (indicative)", "SOC 2 Availability A1.3 (when in scope; indicative)"}
	for _, option := range options {
		repository := ReadinessRepository{ID: option.ID, FullName: option.FullName, AccountLogin: option.AccountLogin, Checks: []ReadinessCheck{}}
		add := func(id, title, status, evidence, recommendation string, mappings []string) {
			repository.Checks = append(repository.Checks, ReadinessCheck{ID: id, Title: title, Status: status, Evidence: evidence, Recommendation: recommendation, Frameworks: mappings})
			switch status {
			case "meets_policy":
				report.Counts.MeetsPolicy++
			case "needs_attention":
				report.Counts.NeedsAttention++
			case "not_verified":
				report.Counts.NotVerified++
			case "not_applicable":
				report.Counts.NotApplicable++
			}
		}
		destination, hasStorage := storageByID[option.InstallationID]
		configured := hasStorage && (DestinationView{
			Provider: destination.Provider, Bucket: destination.Bucket, Region: destination.Region,
			AuthType: destination.AuthType, RoleARN: destination.RoleARN, HasAccessKeys: destination.HasAccessKeys,
			AzureAccount: destination.AzureAccount, AzureContainer: destination.AzureContainer,
			AzureTenantID: destination.AzureTenantID, AzureClientID: destination.AzureClientID, HasAzureClientSecret: destination.HasAzureClientSecret,
		}).isConfigured()
		coverageStatus := "needs_attention"
		if option.BackupEnabled && option.Available && option.Status == "active" && allowed[option.ID] && configured {
			coverageStatus = "meets_policy"
		}
		add("coverage", "Backup coverage", coverageStatus,
			fmt.Sprintf("Backup selected: %t; inventory available: %t; installation: %s; entitled: %t; storage configured: %t.", option.BackupEnabled, option.Available, option.Status, allowed[option.ID], configured),
			"Enable backups, ensure the repository is accessible, resolve paused connections and configure storage.", backupMapping)
		stat := statsByID[option.ID]
		freshStatus, freshEvidence := "needs_attention", "No successful snapshot with an object key and valid completion time is recorded."
		if stat.LastSuccessAt != nil {
			age := now.Sub(*stat.LastSuccessAt).Hours()
			freshEvidence = fmt.Sprintf("Last recorded successful snapshot: %s; age %.2f hours; policy maximum %d hours.", stat.LastSuccessAt.UTC().Format(time.RFC3339), age, policy.MaxBackupAgeHours)
			if age <= float64(policy.MaxBackupAgeHours) {
				freshStatus = "meets_policy"
			}
		}
		add("freshness", "Recorded backup freshness", freshStatus, freshEvidence, "Run a successful backup and investigate missed or failed scheduled runs.", backupMapping)
		total := stat.Succeeded + stat.Failed
		reliabilityStatus := "not_verified"
		rateEvidence := fmt.Sprintf("%d completed snapshot records, %d failures, %d pending/running records, %d unusable terminal records in the reporting window. Minimum success rate: %.2f%%.", stat.Succeeded, stat.Failed, stat.InProgress, stat.Unusable, policy.MinimumSuccessRate)
		if total > 0 {
			rate := float64(stat.Succeeded) * 100 / float64(total)
			rateEvidence += fmt.Sprintf(" Observed terminal-run success rate: %.2f%%.", rate)
			reliabilityStatus = "needs_attention"
			if rate >= policy.MinimumSuccessRate {
				reliabilityStatus = "meets_policy"
			}
		}
		if stat.Unusable > 0 {
			reliabilityStatus = "not_verified"
		}
		add("reliability", "Recorded backup reliability", reliabilityStatus, rateEvidence, "Investigate failures or incomplete evidence; review ongoing runs. This rate excludes pending/running jobs and is not a scheduling-completeness measure.", backupMapping)
		retentionStatus, retentionEvidence := "not_verified", "No storage retention configuration is recorded."
		if configured {
			retentionStatus = "needs_attention"
			retentionEvidence = fmt.Sprintf("Configured retention: %d days; policy minimum: %d days. Actual object retention has not been verified.", destination.RetentionDays, policy.MinimumRetentionDays)
			if destination.RetentionDays >= policy.MinimumRetentionDays {
				retentionStatus = "meets_policy"
			}
		}
		add("retention", "Configured retention", retentionStatus, retentionEvidence, "Confirm your required retention policy and verify actual stored archives and lifecycle rules.", backupMapping)
		connectionStatus, connectionEvidence := "not_verified", "No recorded storage test is available for this configuration."
		if configured && destination.LastTestAt != nil && destination.LastTestPassed != nil {
			connectionEvidence = fmt.Sprintf("Storage authentication: %s; last test: %s; successful: %t. No live test was performed for this report.", destination.AuthType, destination.LastTestAt.UTC().Format(time.RFC3339), *destination.LastTestPassed)
			if !*destination.LastTestPassed {
				connectionStatus = "needs_attention"
			} else if !destination.LastTestAt.After(now) && now.Sub(*destination.LastTestAt) <= time.Duration(policy.MaxBackupAgeHours)*time.Hour {
				connectionStatus = "meets_policy"
			}
		}
		add("storage_connection", "Recorded storage permission test", connectionStatus, connectionEvidence, "Test the current storage connection. Successful tests verify probe write/read/list/cleanup only; stale tests need repeating.", backupMapping)
		restore := restoreByID[option.ID]
		restoreStatus := "needs_attention"
		if restore.completed > 0 {
			restoreStatus = "meets_policy"
		}
		add("restore_activity", "Recorded restore activity", restoreStatus, fmt.Sprintf("%d completed restore jobs and %d failed restore jobs for snapshots of this source repository in the reporting window. Completed jobs are not content-validation evidence.", restore.completed, restore.failed), "Perform a controlled restore within the reporting period, then verify its recovered content.", restoreMapping)
		add("restore_validation", "Recovered content validation", "not_verified", "This version does not record independent verification of restored Git history, LFS objects or application behavior.", "Verify recovered content and document the outcome outside this report. Do not treat a completed job as a verified recovery test.", restoreMapping)
		add("archive_integrity", "Live archive availability and integrity", "not_verified", "Storage object existence and archive integrity were not checked by this assessment.", "Confirm retained snapshots exist and test archive integrity through a controlled recovery.", backupMapping)
		report.Repositories = append(report.Repositories, repository)
	}
	return report, nil
}
