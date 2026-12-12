package githubbackup

import (
	"sort"
	"time"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
)

const (
	// Default daily freshness threshold; configured intervals also allow two hours of slack.
	staleBackupAge   = 26 * time.Hour
	overviewDays     = 14
	overviewRunLimit = 10000
	recentRunLimit   = 10
	overviewWindow   = 30 * 24 * time.Hour
)

// Repository health values reported by the overview.
const (
	HealthHealthy   = "healthy"
	HealthFailing   = "failing"
	HealthStale     = "stale"
	HealthPending   = "pending"
	HealthNoStorage = "no_storage"
	// HealthPaused: the repository is outside account or repository allowances.
	HealthPaused = "paused"
)

type Overview struct {
	GeneratedAt   time.Time                `json:"generated_at"`
	WindowDays    int                      `json:"window_days"`
	Totals        OverviewTotals           `json:"totals"`
	Installations []OverviewInstallation   `json:"installations"`
	Repositories  []OverviewRepository     `json:"repositories"`
	Daily         []OverviewDay            `json:"daily"`
	RecentRuns    []OverviewRun            `json:"recent_runs"`
	Health        map[string]int           `json:"health"`
	Restores      OverviewRestoreBreakdown `json:"restores"`
	Plan          PlanUsage                `json:"plan"`
}

type OverviewTotals struct {
	ConnectedAccounts     int        `json:"connected_accounts"`
	ActiveAccounts        int        `json:"active_accounts"`
	AccountsWithStorage   int        `json:"accounts_with_storage"`
	RepositoriesKnown     int        `json:"repositories_known"`
	RepositoriesProtected int        `json:"repositories_protected"`
	PrivateProtected      int        `json:"private_protected"`
	Succeeded24h          int        `json:"succeeded_24h"`
	Failed24h             int        `json:"failed_24h"`
	Succeeded7d           int        `json:"succeeded_7d"`
	Failed7d              int        `json:"failed_7d"`
	SuccessRate7d         float64    `json:"success_rate_7d"` // -1 when no runs finished in the window
	InProgress            int        `json:"in_progress"`
	SnapshotsInWindow     int        `json:"snapshots_in_window"`
	BytesInWindow         int64      `json:"bytes_in_window"`
	LastSuccessAt         *time.Time `json:"last_success_at,omitempty"`
	NextScheduledAt       *time.Time `json:"next_scheduled_at,omitempty"`
}

type OverviewInstallation struct {
	ID                    string     `json:"id"`
	AccountLogin          string     `json:"account_login"`
	AccountType           string     `json:"account_type"`
	Status                string     `json:"status"`
	StorageConfigured     bool       `json:"storage_configured"`
	Provider              string     `json:"provider"`
	AzureAccount          string     `json:"azure_account,omitempty"`
	AzureContainer        string     `json:"azure_container,omitempty"`
	Bucket                string     `json:"bucket,omitempty"`
	Region                string     `json:"region,omitempty"`
	RepositoriesKnown     int        `json:"repositories_known"`
	RepositoriesProtected int        `json:"repositories_protected"`
	LastSuccessAt         *time.Time `json:"last_success_at,omitempty"`
	PlanPaused            bool       `json:"plan_paused"`
}

type OverviewRepository struct {
	backupInterval    time.Duration
	ID                string     `json:"id"`
	InstallationID    string     `json:"installation_id"`
	AccountLogin      string     `json:"account_login"`
	FullName          string     `json:"full_name"`
	Private           bool       `json:"private"`
	Health            string     `json:"health"`
	LastSuccessAt     *time.Time `json:"last_success_at,omitempty"`
	LastSizeBytes     int64      `json:"last_size_bytes"`
	LastRunStatus     string     `json:"last_run_status,omitempty"`
	LastRunAt         *time.Time `json:"last_run_at,omitempty"`
	LastError         string     `json:"last_error,omitempty"`
	NextBackupAt      *time.Time `json:"next_backup_at,omitempty"`
	SnapshotsInWindow int        `json:"snapshots_in_window"`
}

type OverviewDay struct {
	Date      string `json:"date"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
	Bytes     int64  `json:"bytes"`
}

type OverviewRun struct {
	ID           string     `json:"id"`
	RepositoryID string     `json:"repository_id"`
	FullName     string     `json:"full_name"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	SizeBytes    int64      `json:"size_bytes"`
	ErrorMessage string     `json:"error_message,omitempty"`
}

type OverviewRestoreBreakdown struct {
	Completed  int `json:"completed"`
	Failed     int `json:"failed"`
	InProgress int `json:"in_progress"`
}

// BuildOverview summarises GitHub backup coverage and health for one Vault Backup
// organization. Only runs created within the last 30 days are read.
func BuildOverview(db *gorm.DB, orgID string, now time.Time) (*Overview, error) {
	now = now.UTC()
	overview := &Overview{
		GeneratedAt:   now,
		WindowDays:    int(overviewWindow / (24 * time.Hour)),
		Installations: []OverviewInstallation{},
		Repositories:  []OverviewRepository{},
		RecentRuns:    []OverviewRun{},
		Health:        map[string]int{HealthHealthy: 0, HealthFailing: 0, HealthStale: 0, HealthPending: 0, HealthNoStorage: 0, HealthPaused: 0},
	}
	overview.Totals.SuccessRate7d = -1

	var installations []models.GitHubInstallation
	if err := db.Where("org_id = ?", orgID).Order("account_login ASC").Find(&installations).Error; err != nil {
		return nil, err
	}
	entitled, usage, err := OrgPlan(db, orgID)
	if err != nil {
		return nil, err
	}
	overview.Plan = usage
	allowedRepositories, err := RepositoryPlan(db, orgID)
	if err != nil {
		return nil, err
	}
	installationIDs := make([]string, 0, len(installations))
	for _, installation := range installations {
		installationIDs = append(installationIDs, installation.ID)
	}

	// Days are UTC calendar days, oldest first.
	dayIndex := map[string]int{}
	for i := overviewDays - 1; i >= 0; i-- {
		date := now.AddDate(0, 0, -i).Format("2006-01-02")
		dayIndex[date] = len(overview.Daily)
		overview.Daily = append(overview.Daily, OverviewDay{Date: date})
	}
	if len(installationIDs) == 0 {
		return overview, nil
	}
	var organization models.Organization
	if err := db.First(&organization, "id = ?", orgID).Error; err != nil {
		return nil, err
	}

	var destinations []models.GitHubStorageDestination
	if err := db.Where("installation_id IN ?", installationIDs).Find(&destinations).Error; err != nil {
		return nil, err
	}
	destinationByInstallation := map[string]models.GitHubStorageDestination{}
	for _, destination := range destinations {
		destinationByInstallation[destination.InstallationID] = destination
	}

	var repositories []models.GitHubRepository
	if err := db.Where("installation_id IN ? AND available = ?", installationIDs, true).
		Order("full_name ASC").Find(&repositories).Error; err != nil {
		return nil, err
	}
	repositoryByID := map[string]models.GitHubRepository{}
	repositoryIDs := make([]string, 0, len(repositories))
	for _, repository := range repositories {
		repositoryByID[repository.ID] = repository
		repositoryIDs = append(repositoryIDs, repository.ID)
	}

	var runs []models.GitHubBackupRun
	if len(repositoryIDs) > 0 {
		if err := db.Where("repository_id IN ? AND created_at >= ?", repositoryIDs, now.Add(-overviewWindow)).
			Order("created_at DESC").Limit(overviewRunLimit).Find(&runs).Error; err != nil {
			return nil, err
		}
		var restores []struct {
			Status string
			Count  int
		}
		if err := db.Model(&models.GitHubRestoreRun{}).Select("status, count(*) AS count").
			Where("target_repository_id IN ? OR bulk_org_id = ?", repositoryIDs, orgID).Group("status").Scan(&restores).Error; err != nil {
			return nil, err
		}
		for _, restore := range restores {
			switch restore.Status {
			case "completed":
				overview.Restores.Completed += restore.Count
			case "failed":
				overview.Restores.Failed += restore.Count
			default:
				overview.Restores.InProgress += restore.Count
			}
		}
	}

	type repositoryStats struct {
		latest      *models.GitHubBackupRun
		latestDone  *models.GitHubBackupRun // newest completed or failed
		lastSuccess *models.GitHubBackupRun
		snapshots   int
	}
	stats := map[string]*repositoryStats{}
	for i := range runs {
		run := &runs[i] // runs are newest first
		repoStats := stats[run.RepositoryID]
		if repoStats == nil {
			repoStats = &repositoryStats{}
			stats[run.RepositoryID] = repoStats
		}
		if repoStats.latest == nil {
			repoStats.latest = run
		}
		finishedAt := run.CreatedAt
		if run.CompletedAt != nil {
			finishedAt = *run.CompletedAt
		}
		switch run.Status {
		case "completed":
			if repoStats.latestDone == nil {
				repoStats.latestDone = run
			}
			if repoStats.lastSuccess == nil {
				repoStats.lastSuccess = run
			}
			repoStats.snapshots++
			overview.Totals.SnapshotsInWindow++
			overview.Totals.BytesInWindow += run.SizeBytes
			if finishedAt.After(now.Add(-24 * time.Hour)) {
				overview.Totals.Succeeded24h++
			}
			if finishedAt.After(now.Add(-7 * 24 * time.Hour)) {
				overview.Totals.Succeeded7d++
			}
			if index, ok := dayIndex[finishedAt.UTC().Format("2006-01-02")]; ok {
				overview.Daily[index].Succeeded++
				overview.Daily[index].Bytes += run.SizeBytes
			}
		case "failed":
			if repoStats.latestDone == nil {
				repoStats.latestDone = run
			}
			if finishedAt.After(now.Add(-24 * time.Hour)) {
				overview.Totals.Failed24h++
			}
			if finishedAt.After(now.Add(-7 * 24 * time.Hour)) {
				overview.Totals.Failed7d++
			}
			if index, ok := dayIndex[finishedAt.UTC().Format("2006-01-02")]; ok {
				overview.Daily[index].Failed++
			}
		default:
			overview.Totals.InProgress++
		}
		if len(overview.RecentRuns) < recentRunLimit {
			overview.RecentRuns = append(overview.RecentRuns, OverviewRun{
				ID:           run.ID,
				RepositoryID: run.RepositoryID,
				FullName:     repositoryByID[run.RepositoryID].FullName,
				Status:       run.Status,
				CreatedAt:    run.CreatedAt,
				CompletedAt:  run.CompletedAt,
				SizeBytes:    run.SizeBytes,
				ErrorMessage: run.ErrorMessage,
			})
		}
	}
	if finished := overview.Totals.Succeeded7d + overview.Totals.Failed7d; finished > 0 {
		overview.Totals.SuccessRate7d = float64(overview.Totals.Succeeded7d) / float64(finished)
	}

	installationIndex := map[string]int{}
	for _, installation := range installations {
		destination := destinationByInstallation[installation.ID]
		configured := DestinationResponse(&destination).Configured
		item := OverviewInstallation{
			ID:                installation.ID,
			AccountLogin:      installation.AccountLogin,
			AccountType:       installation.AccountType,
			Status:            installation.Status,
			StorageConfigured: configured,
			Provider:          storageProvider(&destination),
			AzureAccount:      destination.AzureAccount,
			AzureContainer:    destination.AzureContainer,
			PlanPaused:        installation.Status == "active" && !entitled[installation.ID],
		}
		if configured {
			item.Bucket = destination.Bucket
			item.Region = destination.Region
			overview.Totals.AccountsWithStorage++
		}
		if installation.Status == "active" {
			overview.Totals.ActiveAccounts++
		}
		installationIndex[installation.ID] = len(overview.Installations)
		overview.Installations = append(overview.Installations, item)
	}
	overview.Totals.ConnectedAccounts = len(installations)

	for _, repository := range repositories {
		index := installationIndex[repository.InstallationID]
		installation := &overview.Installations[index]
		installation.RepositoriesKnown++
		overview.Totals.RepositoriesKnown++
		if !repository.BackupEnabled {
			continue
		}
		installation.RepositoriesProtected++
		overview.Totals.RepositoriesProtected++
		if repository.Private {
			overview.Totals.PrivateProtected++
		}

		item := OverviewRepository{
			ID:             repository.ID,
			InstallationID: repository.InstallationID,
			AccountLogin:   installation.AccountLogin,
			FullName:       repository.FullName,
			Private:        repository.Private,
			NextBackupAt:   repository.NextBackupAt,
		}
		interval, err := EffectiveBackupInterval(organization.BackupInterval, repository.BackupInterval)
		if err != nil {
			return nil, err
		}
		item.backupInterval = interval
		var latestDone *models.GitHubBackupRun
		if repoStats := stats[repository.ID]; repoStats != nil {
			latestDone = repoStats.latestDone
			item.SnapshotsInWindow = repoStats.snapshots
			if repoStats.latest != nil {
				createdAt := repoStats.latest.CreatedAt
				item.LastRunAt = &createdAt
				item.LastRunStatus = repoStats.latest.Status
			}
			if repoStats.latestDone != nil && repoStats.latestDone.Status == "failed" {
				item.LastError = repoStats.latestDone.ErrorMessage
			}
			if repoStats.lastSuccess != nil {
				item.LastSuccessAt = repoStats.lastSuccess.CompletedAt
				if item.LastSuccessAt == nil {
					createdAt := repoStats.lastSuccess.CreatedAt
					item.LastSuccessAt = &createdAt
				}
				item.LastSizeBytes = repoStats.lastSuccess.SizeBytes
			}
		}
		if item.LastSuccessAt == nil && repository.LastBackupAt != nil {
			item.LastSuccessAt = repository.LastBackupAt
		}
		item.Health = repositoryHealth(item, latestDone, installation.StorageConfigured, now)
		if installation.PlanPaused || !allowedRepositories[repository.ID] {
			item.Health = HealthPaused
		}
		overview.Health[item.Health]++

		if item.LastSuccessAt != nil {
			if overview.Totals.LastSuccessAt == nil || item.LastSuccessAt.After(*overview.Totals.LastSuccessAt) {
				overview.Totals.LastSuccessAt = item.LastSuccessAt
			}
			if installation.LastSuccessAt == nil || item.LastSuccessAt.After(*installation.LastSuccessAt) {
				installation.LastSuccessAt = item.LastSuccessAt
			}
		}
		if installation.StorageConfigured && installation.Status == "active" && item.Health != HealthPaused && item.NextBackupAt != nil &&
			(overview.Totals.NextScheduledAt == nil || item.NextBackupAt.Before(*overview.Totals.NextScheduledAt)) {
			overview.Totals.NextScheduledAt = item.NextBackupAt
		}
		overview.Repositories = append(overview.Repositories, item)
	}

	// Problems first, then alphabetical.
	rank := map[string]int{HealthFailing: 0, HealthNoStorage: 1, HealthPaused: 2, HealthStale: 3, HealthPending: 4, HealthHealthy: 5}
	sort.SliceStable(overview.Repositories, func(i, j int) bool {
		return rank[overview.Repositories[i].Health] < rank[overview.Repositories[j].Health]
	})
	return overview, nil
}

func repositoryHealth(repository OverviewRepository, latestDone *models.GitHubBackupRun, storageConfigured bool, now time.Time) string {
	staleAge := staleBackupAge
	if repository.backupInterval > 0 {
		staleAge = repository.backupInterval
	}
	switch {
	case !storageConfigured:
		return HealthNoStorage
	case latestDone != nil && latestDone.Status == "failed":
		return HealthFailing
	case repository.LastSuccessAt == nil:
		return HealthPending
	case repository.backupInterval > 0 && now.Sub(*repository.LastSuccessAt) > staleAge && now.Sub(*repository.LastSuccessAt)-staleAge > 2*time.Hour:
		return HealthStale
	case repository.backupInterval == 0 && now.Sub(*repository.LastSuccessAt) > staleAge:
		return HealthStale
	default:
		return HealthHealthy
	}
}
