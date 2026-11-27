package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestPostgresSuperAdminManagement(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.User{}, &models.Organization{}, &models.OrgMember{},
		&models.GitHubInstallation{}, &models.GitHubRepository{}, &models.GitHubBackupRun{},
		&models.GitHubRestoreRun{}, &models.GitHubStorageDestination{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	s := githubAuthTestServer()
	s.db = tx
	admin := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com", IsSuperAdmin: true}
	hash, _ := bcrypt.GenerateFromPassword([]byte("secure-password"), bcrypt.MinCost)
	user := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com", PasswordHash: string(hash)}
	org := models.Organization{ID: uuid.NewString(), Name: "Managed workspace"}
	installation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstalledByUserID: user.ID,
		InstallationID: time.Now().UnixNano(), AccountType: "User", Status: "active"}
	repo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: installation.ID, GitHubRepoID: time.Now().UnixNano(), FullName: "test/repo", BackupEnabled: true, Available: true}
	backup := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: repo.ID, Status: "completed", S3Key: "snapshot", ScheduledFor: time.Now()}
	for _, item := range []any{&admin, &user, &org, &installation, &repo, &backup,
		&models.OrgMember{ID: uuid.NewString(), OrgID: org.ID, UserID: user.ID, Role: models.RoleOwner, Status: models.MemberStatusActive}} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	adminToken, err := auth.GenerateJWT(&admin, s.cfg.JWTSecret)
	if err != nil {
		t.Fatal(err)
	}
	userToken, err := auth.GenerateJWT(&user, s.cfg.JWTSecret)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(s)
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	expect := func(method, path, body, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := request(method, path, body, token)
		if w.Code != status {
			t.Fatalf("%s %s: got %d (%s), want %d", method, path, w.Code, w.Body.String(), status)
		}
		return w
	}
	expect("GET", "/superadmin/overview", "", userToken, 403)
	expect("GET", "/superadmin/overview", "", "", 401)
	expect("GET", "/superadmin/overview", "", "invalid", 401)
	w := expect("GET", "/superadmin/overview", "", adminToken, 200)
	var overview SuperAdminOverview
	if err := json.Unmarshal(w.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, summary := range overview.Organizations {
		if summary.ID == org.ID {
			found = true
			if summary.Snapshots != 1 || summary.Repositories != 1 || summary.SelectedRepositories != 1 || summary.FailedBackups != 0 {
				t.Fatalf("incorrect metrics: %+v", summary)
			}
		}
	}
	if !found {
		t.Fatal("missing organization")
	}
	expect("PATCH", "/superadmin/users/"+admin.ID+"/access", `{"is_blocked":true}`, adminToken, 400)
	expect("PATCH", "/superadmin/users/"+admin.ID+"/super-admin", `{"is_super_admin":false}`, adminToken, 400)
	rolePath := "/superadmin/users/" + user.ID + "/super-admin"
	expect("PATCH", rolePath, `{"is_super_admin":true}`, adminToken, 200)
	expect("GET", "/superadmin/overview", "", userToken, 200)
	expect("PATCH", rolePath, `{"is_super_admin":false}`, adminToken, 200)
	expect("GET", "/superadmin/overview", "", userToken, 403)
	accessPath := "/superadmin/users/" + user.ID + "/access"
	expect("PATCH", accessPath, `{}`, adminToken, 400)
	expect("PATCH", accessPath, `{"is_blocked":true}`, adminToken, 200)
	expect("GET", "/user/me", "", userToken, 403)
	expect("POST", "/auth/login", `{"email":"`+user.Email+`","password":"secure-password"}`, "", 403)
	var blocked models.User
	if err := tx.First(&blocked, "id = ?", user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := auth.GenerateJWT(&blocked, s.cfg.JWTSecret); err == nil {
		t.Fatal("blocked account issued JWT")
	}
	expect("PATCH", accessPath, `{"is_blocked":false}`, adminToken, 200)
	expect("GET", "/user/me", "", userToken, 401)
	expect("POST", "/auth/login", `{"email":"`+user.Email+`","password":"secure-password"}`, "", 200)
	expect("PATCH", "/superadmin/users/missing/access", `{"is_blocked":true}`, adminToken, 404)
}
