package api

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresBackupIntervals(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.User{}, &models.Organization{}, &models.OrgMember{}, &models.GitHubInstallation{}, &models.GitHubRepository{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	s := githubAuthTestServer()
	s.db = tx
	user := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	org := models.Organization{ID: uuid.NewString(), Name: "interval test"}
	member := models.OrgMember{ID: uuid.NewString(), OrgID: org.ID, UserID: user.ID, Role: models.RoleMaintainer, Status: models.MemberStatusActive}
	installation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: time.Now().UnixNano(), Status: "active"}
	repo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: installation.ID, GitHubRepoID: time.Now().UnixNano(), FullName: "test/repo", BackupEnabled: true}
	for _, item := range []any{&user, &org, &member, &installation, &repo} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	token, err := auth.GenerateJWT(&user, s.cfg.JWTSecret)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(s)
	check := func(path, body string, status int) {
		t.Helper()
		req := httptest.NewRequest("PUT", "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	workspacePath := "/organization/backup-interval"
	repoPath := "/github/installations/" + installation.ID + "/repositories/" + repo.ID + "/backup-interval"
	check(workspacePath, `{"backup_interval":"24h"}`, 200)
	if err := tx.First(&repo, "id = ?", repo.ID).Error; err != nil {
		t.Fatal(err)
	}
	if repo.NextBackupAt == nil || time.Until(*repo.NextBackupAt) < 23*time.Hour {
		t.Fatal("workspace change did not reschedule inherited repository")
	}
	check(repoPath, `{"backup_interval":"1m"}`, 200)
	if err := tx.First(&repo, "id = ?", repo.ID).Error; err != nil {
		t.Fatal(err)
	}
	next := *repo.NextBackupAt
	check(repoPath, `{"backup_interval":"1m"}`, 200)
	if err := tx.First(&repo, "id = ?", repo.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !repo.NextBackupAt.Equal(next) {
		t.Fatal("unchanged interval postponed next backup")
	}
	check(workspacePath, `{"backup_interval":"2d"}`, 200)
	if err := tx.First(&repo, "id = ?", repo.ID).Error; err != nil {
		t.Fatal(err)
	}
	if repo.BackupInterval != "1m" || !repo.NextBackupAt.Equal(next) {
		t.Fatal("workspace update changed repository override")
	}
	check(repoPath, `{"backup_interval":""}`, 200)
	if err := tx.First(&repo, "id = ?", repo.ID).Error; err != nil {
		t.Fatal(err)
	}
	if repo.BackupInterval != "" || time.Until(*repo.NextBackupAt) < 47*time.Hour {
		t.Fatal("cleared override did not inherit workspace interval")
	}
	check(workspacePath, `{"backup_interval":"0m"}`, 400)
	check(repoPath, `{"backup_interval":"1s"}`, 400)
	check(workspacePath, `{}`, 400)
	check(workspacePath, `{"backup_interval":null}`, 400)
	check(workspacePath, `{"backup_interval":"1h","unknown":true}`, 400)
	req := httptest.NewRequest("PUT", "/api/v1"+workspacePath, strings.NewReader(`{"backup_interval":"1h"}`))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("unauthenticated update: %d", w.Code)
	}
	check("/github/installations/"+installation.ID+"/repositories/missing/backup-interval", `{"backup_interval":"1h"}`, 404)
	for _, role := range []models.OrgRole{models.RoleOwner, models.RoleAdmin, models.RoleViewer} {
		if err := tx.Model(&member).Update("role", role).Error; err != nil {
			t.Fatal(err)
		}
		status := 200
		if role == models.RoleViewer {
			status = 403
		}
		check(workspacePath, `{"backup_interval":"1h"}`, status)
		check(repoPath, `{"backup_interval":"1m"}`, status)
	}
	other := models.GitHubInstallation{ID: uuid.NewString(), OrgID: uuid.NewString(), InstallationID: time.Now().UnixNano()}
	if err := tx.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	check("/github/installations/"+other.ID+"/repositories/"+repo.ID+"/backup-interval", `{"backup_interval":"1h"}`, 404)
}
