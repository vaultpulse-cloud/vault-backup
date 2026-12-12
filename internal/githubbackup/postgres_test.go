package githubbackup

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/githubapp"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/secure"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// These tests exercise the hand-written SQL against a real schema.
// It runs inside a transaction that is always rolled back. Run with e.g.
// VAULTPULSE_TEST_DATABASE_URL="host=localhost user=postgres password=postgres dbname=cloudbackup_db port=5432 sslmode=disable" go test ./internal/githubbackup -run Postgres
func TestPostgresQueries(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	if err := secure.Init("nZISoUCR06COqupbSKIqmg0Q/szDpXINKHXAfxm5tW4="); err != nil {
		t.Fatal(err)
	}
	conn, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.AutoMigrate(&models.GitHubInstallation{}, &models.GitHubRepository{}, &models.GitHubStorageDestination{},
		&models.GitHubBackupRun{}, &models.GitHubRestoreRun{}, &models.Organization{}); err != nil {
		t.Fatal(err)
	}
	tx := conn.Begin()
	defer tx.Rollback()

	orgID := "org-test-" + uuid.NewString()
	if err := tx.Create(&models.Organization{ID: orgID, Name: "test"}).Error; err != nil {
		t.Fatal(err)
	}
	installation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: orgID, InstalledByUserID: "usr-test",
		InstallationID: -int64(uuid.New().ID()), GitHubAccountID: 1, AccountLogin: "test", AccountType: "Organization", Status: "active",
		CreatedAt: time.Now().Add(-time.Hour)}
	if err := tx.Create(&installation).Error; err != nil {
		t.Fatal(err)
	}
	// Multiple GitHub organizations are supported without a subscription limit.
	extra := models.GitHubInstallation{ID: uuid.NewString(), OrgID: orgID, InstalledByUserID: "usr-test",
		InstallationID: -int64(uuid.New().ID()), GitHubAccountID: 3, AccountLogin: "extra", AccountType: "Organization", Status: "active"}
	if err := tx.Create(&extra).Error; err != nil {
		t.Fatal(err)
	}
	if err := RequireEntitled(tx, &installation); err != nil {
		t.Fatalf("oldest organization should be entitled: %v", err)
	}
	if err := RequireEntitled(tx, &extra); err != nil {
		t.Fatalf("second organization must be available: %v", err)
	}
	personal := models.GitHubInstallation{ID: uuid.NewString(), OrgID: orgID, InstalledByUserID: "usr-test",
		InstallationID: -int64(uuid.New().ID()), GitHubAccountID: 4, AccountLogin: "personal", AccountType: "User", Status: "active"}
	if err := tx.Create(&personal).Error; err != nil {
		t.Fatal(err)
	}
	if err := RequireEntitled(tx, &personal); err != nil {
		t.Fatalf("personal connection alongside organizations must be available: %v", err)
	}
	var manyRepos []githubapp.Repository
	for i := 0; i < 12; i++ {
		manyRepos = append(manyRepos, githubapp.Repository{ID: int64(1000 + i), FullName: fmt.Sprintf("personal/repo%d", i), DefaultBranch: "main"})
	}
	if err := SyncRepositories(tx, personal.ID, manyRepos); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRepositorySelection(tx, orgID, personal.ID, len(manyRepos)); err != nil {
		t.Fatalf("selection of more than ten repositories must succeed: %v", err)
	}
	if err := tx.Model(&models.GitHubRepository{}).Where("installation_id = ?", personal.ID).Update("backup_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	allowedRepos, err := RepositoryPlan(tx, orgID)
	if err != nil || len(allowedRepos) != len(manyRepos) {
		t.Fatalf("selected repositories: %d, error: %v", len(allowedRepos), err)
	}
	if err := tx.Where("installation_id = ?", personal.ID).Delete(&models.GitHubRepository{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Delete(&personal).Error; err != nil {
		t.Fatal(err)
	}
	if err := SyncRepositories(tx, extra.ID, []githubapp.Repository{{ID: 201, FullName: "extra/a", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&models.GitHubRepository{}).Where("installation_id = ?", extra.ID).Update("backup_enabled", true).Error; err != nil {
		t.Fatal(err)
	}
	extraDestination, err := New(tx, "", "").GetOrCreateDestination(orgID, extra.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(extraDestination).Updates(map[string]any{"bucket": "bucket", "region": "eu-west-2",
		"role_arn": "arn:aws:iam::123456789012:role/test"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&installation).Updates(map[string]any{"git_hub_account_id": 2}).Error; err != nil {
		t.Fatalf("installation update: %v", err)
	}

	repos := []githubapp.Repository{{ID: 101, FullName: "test/a", DefaultBranch: "main"}, {ID: 102, FullName: "test/b", DefaultBranch: "main"}}
	for i := 0; i < 2; i++ {
		if err := SyncRepositories(tx, installation.ID, repos); err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
	}
	if err := tx.Model(&models.GitHubRepository{}).Where("installation_id = ? AND available = ? AND git_hub_repo_id IN ?",
		installation.ID, true, []int64{101}).Update("backup_enabled", true).Error; err != nil {
		t.Fatalf("selection: %v", err)
	}
	if err := SyncRepositories(tx, installation.ID, repos[:1]); err != nil {
		t.Fatalf("resync: %v", err)
	}
	var stored []models.GitHubRepository
	if err := tx.Where("installation_id = ?", installation.ID).Order("git_hub_repo_id").Find(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || !stored[0].Available || !stored[0].BackupEnabled || stored[1].Available {
		t.Fatalf("unexpected inventory after resync: %+v", stored)
	}

	service := New(tx, "", "")
	destination, err := service.GetOrCreateDestination(orgID, installation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := service.GetOrCreateDestination(orgID, installation.ID); err != nil || again.ID != destination.ID {
		t.Fatalf("second destination lookup: %v", err)
	}
	if _, err := service.EnqueueBackup(orgID, installation.ID, stored[0].ID); !errors.Is(err, ErrDestinationNotConfigured) {
		t.Fatalf("expected ErrDestinationNotConfigured, got %v", err)
	}
	if err := tx.Model(destination).Updates(map[string]any{"bucket": "bucket", "region": "eu-west-2",
		"role_arn": "arn:aws:iam::123456789012:role/test"}).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Model(&models.Organization{}).Where("id = ?", orgID).Update("backup_interval", "2h").Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&stored[0]).Updates(map[string]any{"backup_interval": "1m", "next_backup_at": time.Now().Add(-48 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	service.enqueueScheduledBackups()
	if err := tx.First(&stored[0], "id = ?", stored[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored[0].NextBackupAt == nil || time.Until(*stored[0].NextBackupAt) > time.Minute || time.Until(*stored[0].NextBackupAt) < 50*time.Second {
		t.Fatal("scheduler did not honor repository interval")
	}
	var inherited models.GitHubRepository
	if err := tx.First(&inherited, "installation_id = ?", extra.ID).Error; err != nil {
		t.Fatal(err)
	}
	if inherited.NextBackupAt == nil || time.Until(*inherited.NextBackupAt) < 119*time.Minute || time.Until(*inherited.NextBackupAt) > 2*time.Hour {
		t.Fatal("scheduler did not honor workspace interval")
	}
	runs, err := service.ListRuns(orgID, installation.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns = %d, %v", len(runs), err)
	}
	if extraRuns, err := service.ListRuns(orgID, extra.ID, 10); err != nil || len(extraRuns) != 1 {
		t.Fatalf("second connection must be scheduled: %d, %v", len(extraRuns), err)
	}
	if _, err := service.EnqueueBackup(orgID, installation.ID, stored[0].ID); !errors.Is(err, ErrBackupAlreadyActive) {
		t.Fatalf("expected ErrBackupAlreadyActive, got %v", err)
	}
	if _, err := service.ListRestores(orgID, installation.ID, 10); err != nil {
		t.Fatalf("ListRestores: %v", err)
	}
	if _, err := service.EnqueueRestore(orgID, installation.ID, runs[0].ID, stored[1].ID); err == nil {
		t.Fatal("restore of an unfinished backup must be rejected")
	}

	now := time.Now().UTC()
	completedAt := now.Add(-time.Hour)
	if err := tx.Model(&runs[0]).Updates(map[string]any{"status": "completed", "size_bytes": 2048, "completed_at": completedAt}).Error; err != nil {
		t.Fatal(err)
	}
	overview, err := BuildOverview(tx, orgID, now)
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	if overview.Plan.Paused != 0 || overview.Plan.OrganizationsUsed != 2 || overview.Health[HealthPaused] != 0 {
		t.Fatalf("unexpected plan usage: %+v", overview.Plan)
	}
	for _, model := range []any{&models.GitHubRepository{}, &models.GitHubStorageDestination{}} {
		if err := tx.Where("installation_id = ?", extra.ID).Delete(model).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Delete(&extra).Error; err != nil {
		t.Fatal(err)
	}
	if overview, err = BuildOverview(tx, orgID, now); err != nil {
		t.Fatal(err)
	}
	if overview.Totals.ConnectedAccounts != 1 || overview.Totals.AccountsWithStorage != 1 || overview.Totals.RepositoriesKnown != 1 ||
		overview.Totals.RepositoriesProtected != 1 || overview.Totals.Succeeded24h != 1 || overview.Totals.BytesInWindow != 2048 ||
		overview.Totals.SuccessRate7d != 1 || len(overview.Repositories) != 1 || overview.Repositories[0].Health != HealthHealthy ||
		len(overview.Daily) != overviewDays || overview.Daily[overviewDays-1].Succeeded != 1 {
		t.Fatalf("unexpected overview: %+v", overview)
	}
	failed := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: stored[0].ID, ScheduledFor: now, Status: "failed",
		CompletedAt: &now, ErrorMessage: "boom", CreatedAt: now}
	if err := tx.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	if overview, err = BuildOverview(tx, orgID, now); err != nil {
		t.Fatal(err)
	}
	if repo := overview.Repositories[0]; repo.Health != HealthFailing || repo.LastError != "boom" || repo.LastSizeBytes != 2048 ||
		overview.Totals.SuccessRate7d != 0.5 || overview.RecentRuns[0].FullName != "test/a" {
		t.Fatalf("unexpected overview after failure: %+v", overview)
	}
	if empty, err := BuildOverview(tx, "org-without-github", now); err != nil || empty.Totals.ConnectedAccounts != 0 || len(empty.Daily) != overviewDays {
		t.Fatalf("empty overview: %+v, %v", empty, err)
	}

	if err := tx.Model(&runs[0]).Update("s3_key", "test/archive.tar.gz").Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&stored[1]).Updates(map[string]any{"size_kb": 12, "available": true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueRestore(orgID, installation.ID, runs[0].ID, stored[1].ID); !errors.Is(err, ErrRestoreTargetNotEmpty) {
		t.Fatalf("expected ErrRestoreTargetNotEmpty, got %v", err)
	}

	if err := tx.Model(&runs[0]).Update("status", "running").Error; err != nil {
		t.Fatal(err)
	}
	if err := RemoveInstallation(tx, orgID, installation.ID); !errors.Is(err, ErrInstallationBusy) {
		t.Fatalf("expected ErrInstallationBusy, got %v", err)
	}
	if err := tx.Model(&runs[0]).Update("status", "succeeded").Error; err != nil {
		t.Fatal(err)
	}
	if err := RemoveInstallation(tx, "other-org", installation.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("another org must not remove this installation, got %v", err)
	}
	if err := RemoveInstallation(tx, orgID, installation.ID); err != nil {
		t.Fatalf("RemoveInstallation: %v", err)
	}
	for _, model := range []any{&models.GitHubInstallation{}, &models.GitHubRepository{}, &models.GitHubStorageDestination{}, &models.GitHubBackupRun{}} {
		var count int64
		query := tx.Model(model)
		switch model.(type) {
		case *models.GitHubInstallation:
			query = query.Where("id = ?", installation.ID)
		case *models.GitHubBackupRun:
			query = query.Where("id = ?", runs[0].ID)
		default:
			query = query.Where("installation_id = ?", installation.ID)
		}
		if err := query.Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("%T rows left after removal: %d, %v", model, count, err)
		}
	}
}
