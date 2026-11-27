package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestPostgresReadinessReportAPI(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.User{}, &models.Organization{}, &models.OrgMember{}, &models.GitHubInstallation{}, &models.GitHubRepository{}, &models.GitHubStorageDestination{}, &models.GitHubBackupRun{}, &models.GitHubRestoreRun{}, &models.GitHubReadinessReport{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	server := githubAuthTestServer()
	server.db = tx
	owner := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	viewer := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	outsider := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	now := time.Now().UTC()
	org := models.Organization{ID: uuid.NewString(), Name: "Original workspace"}
	other := models.Organization{ID: uuid.NewString(), Name: "Other workspace"}
	ownerMember := models.OrgMember{ID: uuid.NewString(), OrgID: org.ID, UserID: owner.ID, Status: models.MemberStatusActive, Role: models.RoleOwner}
	viewerMember := models.OrgMember{ID: uuid.NewString(), OrgID: org.ID, UserID: viewer.ID, Status: models.MemberStatusActive, Role: models.RoleViewer}
	otherMember := models.OrgMember{ID: uuid.NewString(), OrgID: other.ID, UserID: outsider.ID, Status: models.MemberStatusActive, Role: models.RoleOwner}
	installation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: now.UnixNano(), AccountType: "User", AccountLogin: "personal", Status: "active"}
	foreignInstallation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: other.ID, InstallationID: now.UnixNano() + 1, Status: "active"}
	repo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: installation.ID, GitHubRepoID: now.UnixNano(), FullName: "personal/report-repo", Available: true, BackupEnabled: true}
	foreignRepo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: foreignInstallation.ID, GitHubRepoID: now.UnixNano() + 1, FullName: "foreign/private"}
	for _, item := range []any{&owner, &viewer, &outsider, &org, &other, &ownerMember, &viewerMember, &otherMember, &installation, &foreignInstallation, &repo, &foreignRepo} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	token := func(user *models.User) string {
		t.Helper()
		value, err := auth.GenerateJWT(user, server.cfg.JWTSecret)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	ownerToken, viewerToken, otherToken := token(&owner), token(&viewer), token(&outsider)
	router := NewRouter(server)
	expect := func(method, path, body, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, status, response.Body.String())
		}
		return response
	}
	body := fmt.Sprintf(`{"repository_ids":[%q],"policy":{"window_days":30,"max_backup_age_hours":26,"minimum_retention_days":30,"minimum_success_rate":95}}`, repo.ID)
	expect("GET", "/github/reports", "", "", 401)
	expect("POST", "/github/reports", body, viewerToken, 403)
	repositories := expect("GET", "/github/report-repositories", "", viewerToken, 200)
	if !strings.Contains(repositories.Body.String(), repo.ID) || strings.Contains(repositories.Body.String(), foreignRepo.ID) {
		t.Fatal("repository choices crossed tenants")
	}
	expect("GET", "/github/reports", "", ownerToken, 200)
	for _, invalid := range []string{
		`{}`, `{"repository_ids":[],"policy":null}`,
		strings.Replace(body, `"minimum_success_rate":95`, `"minimum_success_rate":null`, 1),
		strings.Replace(body, `,"minimum_success_rate":95`, "", 1),
		strings.Replace(body, `"window_days":30`, `"window_days":31`, 1),
		strings.Replace(body, `"max_backup_age_hours":26`, `"max_backup_age_hours":0`, 1),
		strings.Replace(body, `"minimum_success_rate":95`, `"minimum_success_rate":101`, 1),
		strings.Replace(body, `"minimum_retention_days":30`, `"minimum_retention_days":3651`, 1),
		strings.Replace(body, `"window_days":30`, `"extra":true,"window_days":30`, 1),
		body + " {}", strings.Repeat(" ", 1<<20) + body,
		strings.Replace(body, fmt.Sprintf("[%q]", repo.ID), fmt.Sprintf("[%q,%q]", repo.ID, repo.ID), 1),
	} {
		expect("POST", "/github/reports", invalid, ownerToken, 400)
	}
	expect("POST", "/github/reports", strings.Replace(body, repo.ID, foreignRepo.ID, 1), ownerToken, 404)
	created := expect("POST", "/github/reports", body, ownerToken, 201)
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil || result.ID == "" {
		t.Fatalf("invalid report ID: %v", err)
	}
	path := "/github/reports/" + result.ID
	initial := expect("GET", path, "", viewerToken, 200)
	var document githubbackup.ReadinessAssessment
	if err := json.Unmarshal(initial.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if document.WorkspaceName != org.Name || len(document.Repositories) != 1 || document.ID != result.ID || document.Version != 1 || document.Counts.NotVerified < 2 {
		t.Fatalf("invalid saved snapshot: %+v", document)
	}
	history := expect("GET", "/github/reports", "", viewerToken, 200)
	var summaries []struct {
		ID     string                       `json:"id"`
		Counts githubbackup.ReadinessCounts `json:"counts"`
	}
	if err := json.Unmarshal(history.Body.Bytes(), &summaries); err != nil || len(summaries) != 1 || summaries[0].ID != result.ID || summaries[0].Counts != document.Counts {
		t.Fatalf("invalid history: %s %v", history.Body.String(), err)
	}
	for _, suffix := range []string{"", "/pdf"} {
		expect("GET", path+suffix, "", otherToken, 404)
	}
	foreignHistory := expect("GET", "/github/reports", "", otherToken, 200)
	if foreignHistory.Body.String() != "[]\n" {
		t.Fatal("foreign report history exposed")
	}
	pdf := expect("GET", path+"/pdf", "", viewerToken, 200)
	if pdf.Header().Get("Content-Type") != "application/pdf" || pdf.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(pdf.Body.String(), "%PDF-") || !strings.Contains(pdf.Header().Get("Content-Disposition"), result.ID+".pdf") {
		t.Fatal("download is not an authenticated PDF attachment")
	}
	if err := tx.Model(&org).Update("name", "Renamed workspace").Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&repo).Updates(map[string]any{"full_name": "renamed/repo", "backup_enabled": false}).Error; err != nil {
		t.Fatal(err)
	}
	unchanged := expect("GET", path, "", viewerToken, 200)
	if unchanged.Body.String() != initial.Body.String() {
		t.Fatal("saved report recalculated after configuration change")
	}
	// Viewers cannot generate; maintainers and admins can.
	for _, role := range []models.OrgRole{models.RoleMaintainer, models.RoleAdmin} {
		if err := tx.Model(&ownerMember).Update("role", role).Error; err != nil {
			t.Fatal(err)
		}
		otherBody := strings.Replace(body, repo.ID, foreignRepo.ID, 1)
		expect("POST", "/github/reports", otherBody, ownerToken, 404)
		expect("POST", "/github/reports", body, ownerToken, 201)
	}
	if err := githubbackup.RemoveInstallation(tx, org.ID, installation.ID); err != nil {
		t.Fatal(err)
	}
	unchanged = expect("GET", path, "", viewerToken, 200)
	if unchanged.Body.String() != initial.Body.String() {
		t.Fatal("connection removal changed historical assessment")
	}
	if err := tx.Model(&viewerMember).Update("status", models.MemberStatusPending).Error; err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/pdf"} {
		expect("GET", path+suffix, "", viewerToken, 403)
	}
	expect("GET", "/github/reports", "", viewerToken, 403)
	expect("GET", "/github/report-repositories", "", viewerToken, 403)
	if err := tx.Model(&ownerMember).Update("role", models.RoleOwner).Error; err != nil {
		t.Fatal(err)
	}
	expect("DELETE", "/organization", "", ownerToken, 204)
	var count int64
	if err := tx.Model(&models.GitHubReadinessReport{}).Where("org_id = ?", org.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("workspace deletion retained reports: %d %v", count, err)
	}
}
