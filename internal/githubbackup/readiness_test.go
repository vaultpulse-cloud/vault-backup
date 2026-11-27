package githubbackup

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/secure"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestReadinessPolicy(t *testing.T) {
	valid := ReadinessPolicy{WindowDays: 30, MaxBackupAgeHours: 26, MinimumRetentionDays: 30, MinimumSuccessRate: 95}
	for _, window := range []int{7, 30, 90} {
		policy := valid
		policy.WindowDays = window
		if err := policy.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, rate := range []float64{0, 100, 95.5} {
		policy := valid
		policy.MinimumSuccessRate = rate
		if err := policy.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	invalid := []ReadinessPolicy{
		{WindowDays: 1, MaxBackupAgeHours: 26, MinimumRetentionDays: 30, MinimumSuccessRate: 95},
		{WindowDays: 30, MaxBackupAgeHours: 0, MinimumRetentionDays: 30, MinimumSuccessRate: 95},
		{WindowDays: 30, MaxBackupAgeHours: 8761, MinimumRetentionDays: 30, MinimumSuccessRate: 95},
		{WindowDays: 30, MaxBackupAgeHours: 26, MinimumRetentionDays: 0, MinimumSuccessRate: 95},
		{WindowDays: 30, MaxBackupAgeHours: 26, MinimumRetentionDays: 3651, MinimumSuccessRate: 95},
	}
	for _, rate := range []float64{-1, 101, math.NaN(), math.Inf(1)} {
		policy := valid
		policy.MinimumSuccessRate = rate
		invalid = append(invalid, policy)
	}
	for _, policy := range invalid {
		if err := policy.Validate(); err == nil {
			t.Fatalf("accepted invalid policy: %+v", policy)
		}
	}
}

func TestPostgresReadinessEvidence(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Organization{}, &models.GitHubInstallation{}, &models.GitHubRepository{}, &models.GitHubStorageDestination{}, &models.GitHubBackupRun{}, &models.GitHubRestoreRun{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	now := time.Now().UTC().Truncate(time.Second)
	org := models.Organization{ID: uuid.NewString(), Name: "Readiness"}
	other := models.Organization{ID: uuid.NewString(), Name: "Other"}
	source := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: now.UnixNano(), AccountLogin: "source", AccountType: "Organization", Status: "active"}
	target := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: now.UnixNano() + 1, AccountLogin: "target", AccountType: "Organization", Status: "active"}
	foreign := models.GitHubInstallation{ID: uuid.NewString(), OrgID: other.ID, InstallationID: now.UnixNano() + 2, Status: "active"}
	repository := models.GitHubRepository{ID: uuid.NewString(), InstallationID: source.ID, GitHubRepoID: now.UnixNano(), FullName: "source/repo", BackupEnabled: true, Available: true}
	targetRepo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: target.ID, GitHubRepoID: now.UnixNano() + 1, FullName: "target/restored", Available: true}
	foreignRepo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: foreign.ID, GitHubRepoID: now.UnixNano() + 2, FullName: "other/private"}
	testedAt, passed := now.Add(-26*time.Hour), true
	storage := models.GitHubStorageDestination{ID: uuid.NewString(), OrgID: org.ID, InstallationID: source.ID, Bucket: "customer-bucket", Region: "eu-west-2", AuthType: "role", RoleARN: "arn:aws:iam::123456789012:role/backups", RetentionDays: 30, LastTestAt: &testedAt, LastTestPassed: &passed}
	successAt := now.Add(-26 * time.Hour)
	success := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: repository.ID, Status: "completed", S3Key: "archive", CompletedAt: &successAt, CreatedAt: successAt.Add(-time.Hour), ScheduledFor: successAt.Add(-time.Hour)}
	restoreAt := now.Add(-time.Hour)
	restore := models.GitHubRestoreRun{ID: uuid.NewString(), BackupRunID: success.ID, TargetRepositoryID: targetRepo.ID, Status: "completed", CompletedAt: &restoreAt}
	for _, item := range []any{&org, &other, &source, &target, &foreign, &repository, &targetRepo, &foreignRepo, &storage, &success, &restore} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	policy := ReadinessPolicy{WindowDays: 30, MaxBackupAgeHours: 26, MinimumRetentionDays: 30, MinimumSuccessRate: 95}
	generate := func() *ReadinessAssessment {
		t.Helper()
		report, err := GenerateReadiness(tx, org.ID, []string{repository.ID}, policy, now)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	check := func(report *ReadinessAssessment, id, status string) ReadinessCheck {
		t.Helper()
		for _, c := range report.Repositories[0].Checks {
			if c.ID == id {
				if c.Status != status {
					t.Fatalf("%s: got %s, want %s (%s)", id, c.Status, status, c.Evidence)
				}
				return c
			}
		}
		t.Fatalf("missing check %s", id)
		return ReadinessCheck{}
	}
	report := generate()
	for _, id := range []string{"coverage", "freshness", "reliability", "retention", "storage_connection", "restore_activity"} {
		check(report, id, "meets_policy")
	}
	check(report, "restore_validation", "not_verified")
	check(report, "archive_integrity", "not_verified")
	if report.Counts.MeetsPolicy != 6 || report.Counts.NotVerified != 2 {
		t.Fatalf("incorrect counts: %+v", report.Counts)
	}
	if err := secure.Init("nZISoUCR06COqupbSKIqmg0Q/szDpXINKHXAfxm5tW4="); err != nil {
		t.Fatal(err)
	}
	key, secret := "AKIA0000000000000000", strings.Repeat("a", 40)
	if err := tx.Model(&storage).Updates(map[string]any{
		"auth_type": "access_keys", "role_arn": "",
		"access_key_id": secure.EncryptedString(key), "secret_access_key": secure.EncryptedString(secret),
	}).Error; err != nil {
		t.Fatal(err)
	}
	keyReport := generate()
	check(keyReport, "coverage", "meets_policy")
	payload, err := json.Marshal(keyReport)
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := ReadinessPDF(keyReport)
	if err != nil {
		t.Fatal(err)
	}
	for _, document := range [][]byte{payload, pdf} {
		if strings.Contains(string(document), key) || strings.Contains(string(document), secret) || strings.Contains(string(document), "secret_access_key") {
			t.Fatal("credential material appeared in report output")
		}
	}
	if _, err := GenerateReadiness(tx, org.ID, []string{foreignRepo.ID}, policy, now); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign repository accepted: %v", err)
	}
	for _, ids := range [][]string{nil, {repository.ID, repository.ID}, {""}} {
		if _, err := GenerateReadiness(tx, org.ID, ids, policy, now); err == nil {
			t.Fatalf("accepted IDs %v", ids)
		}
	}
	if err := tx.Model(&storage).Updates(map[string]any{"retention_days": 29, "last_test_at": now.Add(-26*time.Hour - time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&success).Update("completed_at", now.Add(-26*time.Hour-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	report = generate()
	check(report, "retention", "needs_attention")
	check(report, "freshness", "needs_attention")
	check(report, "storage_connection", "not_verified")
	if err := tx.Model(&storage).Update("last_test_passed", false).Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "storage_connection", "needs_attention")
	// Period boundaries are inclusive; a failure immediately outside is ignored.
	start := now.AddDate(0, 0, -30)
	outside := start.Add(-time.Second)
	failure := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: repository.ID, Status: "failed", CreatedAt: outside.Add(-time.Minute), ScheduledFor: outside, CompletedAt: &outside}
	if err := tx.Create(&failure).Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "reliability", "meets_policy")
	if err := tx.Model(&failure).Update("completed_at", start).Error; err != nil {
		t.Fatal(err)
	}
	if c := check(generate(), "reliability", "needs_attention"); !strings.Contains(c.Evidence, "50.00%") {
		t.Fatalf("wrong period rate: %s", c.Evidence)
	}
	policy.MinimumSuccessRate = 50
	check(generate(), "reliability", "meets_policy")
	policy.WindowDays = 7
	check(generate(), "reliability", "meets_policy")
	policy.WindowDays = 90
	check(generate(), "reliability", "meets_policy")
	// A completed job without an archive key cannot become passing reliability.
	if err := tx.Model(&success).Update("s3_key", "").Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "reliability", "not_verified")
	check(generate(), "freshness", "needs_attention")
	if err := tx.Model(&success).Updates(map[string]any{"s3_key": "archive", "completed_at": now.Add(time.Minute)}).Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "freshness", "needs_attention")
	check(generate(), "reliability", "not_verified")
	if err := tx.Model(&repository).Updates(map[string]any{"available": false, "backup_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "coverage", "needs_attention")
	if err := tx.Model(&source).Update("status", "suspended").Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "coverage", "needs_attention")
	if err := tx.Delete(&storage).Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "retention", "not_verified")
	check(generate(), "storage_connection", "not_verified")
	if err := tx.Where("repository_id = ?", repository.ID).Delete(&models.GitHubBackupRun{}).Error; err != nil {
		t.Fatal(err)
	}
	check(generate(), "reliability", "not_verified")
	check(generate(), "restore_activity", "needs_attention")
}

func TestReadinessPDF(t *testing.T) {
	now := time.Now().UTC()
	report := &ReadinessAssessment{ID: uuid.NewString(), Version: 1, WorkspaceName: "Équipe Łódź 東京", GeneratedAt: now, PeriodStart: now.AddDate(0, 0, -30), Policy: ReadinessPolicy{WindowDays: 30, MaxBackupAgeHours: 26, MinimumRetentionDays: 30, MinimumSuccessRate: 95}, Disclaimer: ReadinessDisclaimer, Limitations: []string{"Final limitation marker"}}
	for i := 0; i < 6; i++ {
		repo := ReadinessRepository{ID: uuid.NewString(), FullName: "équipe/" + strings.Repeat("long-repository-", 18) + "東京", AccountLogin: "équipe"}
		for j := 0; j < 8; j++ {
			repo.Checks = append(repo.Checks, ReadinessCheck{Title: "Recorded backup evidence", Status: "not_verified", Evidence: strings.Repeat("Evidence wraps without clipping. ", 15) + "Evidence ending marker", Recommendation: "Verify the content independently.", Frameworks: []string{"ISO/IEC 27001:2022 Annex A 8.13 (indicative)"}})
		}
		report.Repositories = append(report.Repositories, repo)
	}
	report.Repositories[0].FullName = "équipe/" + strings.Repeat("東", 512)
	document, err := ReadinessPDF(report)
	if err != nil {
		t.Fatal(err)
	}
	if !bytesHasPDF(document) {
		t.Fatal("not a real PDF document")
	}
	file := filepath.Join(t.TempDir(), "readiness.pdf")
	if err := os.WriteFile(file, document, 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"pdfinfo", "pdftotext"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Skip(command + " unavailable")
		}
	}
	info, err := exec.Command("pdfinfo", file).CombinedOutput()
	if err != nil {
		t.Fatalf("invalid PDF: %s %v", info, err)
	}
	output, err := exec.Command("pdftotext", "-layout", file, "-").CombinedOutput()
	if err != nil {
		t.Fatalf("unreadable PDF: %s %v", output, err)
	}
	for _, value := range []string{"Équipe Łódź", "[U+6771]", "Executive summary", "Repository overview", "Final limitation marker", "not ISO/IEC 27001", "Minimum configured retention: 30 days", "Page 1/"} {
		if !strings.Contains(string(output), value) {
			t.Fatalf("PDF missing %q", value)
		}
	}
	if count := strings.Count(string(output), "Evidence ending marker"); count != 48 {
		t.Fatalf("clipped evidence: got %d endings, want 48", count)
	}
	if strings.Count(strings.Join(strings.Fields(string(output)), ""), "[U+6771]") < 512 {
		t.Fatal("long Unicode repository name was clipped in detailed evidence")
	}
}

func TestReadinessPresentationOrdering(t *testing.T) {
	check := func(id, status string) ReadinessCheck {
		return ReadinessCheck{ID: id, Title: id, Status: status, Evidence: "Evidence " + id, Recommendation: "Review " + id}
	}
	repositories := []ReadinessRepository{
		{ID: "healthy", FullName: "account/a-healthy", Checks: []ReadinessCheck{check("passing", "meets_policy")}},
		{ID: "gap", FullName: "account/b-gap", Checks: []ReadinessCheck{check("gap", "not_verified")}},
		{ID: "attention", FullName: "account/z-attention", Checks: []ReadinessCheck{check("pass", "meets_policy"), check("unverified", "not_verified"), check("attention-z", "needs_attention"), check("attention-a", "needs_attention")}},
		{ID: "attention-gap", FullName: "account/a-attention-gap", Checks: []ReadinessCheck{check("gap-1", "not_verified"), check("attention-1", "needs_attention")}},
	}
	before, err := json.Marshal(repositories)
	if err != nil {
		t.Fatal(err)
	}
	ordered := orderedReadinessRepositories(repositories)
	for index, id := range []string{"attention", "attention-gap", "gap", "healthy"} {
		if ordered[index].ID != id {
			t.Fatalf("repository %d: got %s, want %s", index, ordered[index].ID, id)
		}
	}
	for index, id := range []string{"attention-a", "attention-z", "unverified", "pass"} {
		if ordered[0].Checks[index].ID != id {
			t.Fatalf("check %d: got %s, want %s", index, ordered[0].Checks[index].ID, id)
		}
	}
	after, err := json.Marshal(repositories)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("presentation ordering mutated saved evidence")
	}
	report := &ReadinessAssessment{ID: "ordering", WorkspaceName: "Ordering fixture", GeneratedAt: time.Now().UTC(), Repositories: repositories}
	data, err := ReadinessPDF(report)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext unavailable")
	}
	file := filepath.Join(t.TempDir(), "ordering.pdf")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	content, err := exec.Command("pdftotext", file, "-").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	output := string(content)
	last := -1
	for _, marker := range []string{"Evidence attention-a", "Evidence attention-z", "Evidence unverified", "Evidence pass\n", "Evidence attention-1", "Evidence gap-1", "Evidence gap\n", "Evidence passing"} {
		position := strings.Index(output, marker)
		if position <= last {
			t.Fatalf("PDF evidence not prioritized: %q at %d after %d", marker, position, last)
		}
		last = position
	}
}

func bytesHasPDF(data []byte) bool {
	return strings.HasPrefix(string(data), "%PDF-") && strings.Contains(string(data), "%%EOF")
}
