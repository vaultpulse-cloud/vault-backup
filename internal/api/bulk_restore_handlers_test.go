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

func TestPostgresBulkRestoreAPI(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.User{}, &models.Organization{}, &models.OrgMember{}, &models.CloudAccount{},
		&models.GitHubInstallation{}, &models.GitHubInstallState{}, &models.GitHubRepository{},
		&models.GitHubStorageDestination{}, &models.GitHubBackupRun{}, &models.GitHubRestoreRun{}, &models.GitHubReadinessReport{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	owner := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	viewer := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	outsider := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com"}
	org := models.Organization{ID: uuid.NewString(), Name: "Bulk API"}
	other := models.Organization{ID: uuid.NewString(), Name: "Other"}
	ownerMember := models.OrgMember{ID: uuid.NewString(), OrgID: org.ID, UserID: owner.ID, Status: models.MemberStatusActive, Role: models.RoleOwner}
	viewerMember := ownerMember
	viewerMember.ID = uuid.NewString()
	viewerMember.UserID = viewer.ID
	viewerMember.Role = models.RoleViewer
	outsiderMember := ownerMember
	outsiderMember.ID = uuid.NewString()
	outsiderMember.UserID = outsider.ID
	outsiderMember.OrgID = other.ID
	installation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: time.Now().UnixNano(), AccountLogin: "company", AccountType: "Organization", Status: "active"}
	repo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: installation.ID, GitHubRepoID: 1, FullName: "company/private", Private: true}
	completed := time.Now().UTC()
	backup := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: repo.ID, Status: "completed", S3Key: "snapshot.tar.gz", CompletedAt: &completed, ScheduledFor: completed}
	storage := models.GitHubStorageDestination{ID: uuid.NewString(), OrgID: org.ID, InstallationID: installation.ID,
		Bucket: "bulk-backups", Region: "eu-west-2", RoleARN: "arn:aws:iam::123456789012:role/backup"}
	for _, item := range []any{&owner, &viewer, &outsider, &org, &other, &ownerMember, &viewerMember, &outsiderMember, &installation, &repo, &backup, &storage} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	server := githubAuthTestServer()
	server.db = tx
	token := func(user *models.User) string {
		t.Helper()
		jwt, err := auth.GenerateJWT(user, server.cfg.JWTSecret)
		if err != nil {
			t.Fatal(err)
		}
		return jwt
	}
	ownerToken, viewerToken, otherToken := token(&owner), token(&viewer), token(&outsider)
	router := NewRouter(server)
	request := func(method, path, body, jwt string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		if jwt != "" {
			r.Header.Set("Authorization", "Bearer "+jwt)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	id := uuid.NewString()
	payload := fmt.Sprintf(`{"request_id":%q,"repository_ids":[%q],"target_installation_id":%q,"prefix":"","suffix":"-restored"}`, id, repo.ID, installation.ID)
	request("POST", "/github/bulk-restores", payload, "", 401)
	request("POST", "/github/bulk-restores", payload, viewerToken, 403)
	request("GET", "/github/bulk-restore-candidates", "", viewerToken, 403)
	request("GET", "/github/bulk-restores", "", viewerToken, 200)
	request("POST", "/github/bulk-restores", payload, otherToken, 404)
	request("POST", "/github/bulk-restores", `{}`, ownerToken, 400)
	request("POST", "/github/bulk-restores", payload+` {}`, ownerToken, 400)
	request("POST", "/github/bulk-restores", strings.Replace(payload, `"suffix":"-restored"`, `"suffix":"-restored","unknown":true`, 1), ownerToken, 400)
	request("POST", "/github/bulk-restores", strings.Replace(payload, repo.ID, "missing-repository", 1), ownerToken, 404)
	candidates := request("GET", "/github/bulk-restore-candidates", "", ownerToken, 200)
	if !strings.Contains(candidates.Body.String(), repo.FullName) || !strings.Contains(candidates.Body.String(), backup.ID) {
		t.Fatal("missing candidate/snapshot")
	}
	for i := 0; i < 2; i++ {
		request("POST", "/github/bulk-restores", payload, ownerToken, 202)
	}
	var count int64
	if err := tx.Model(&models.GitHubRestoreRun{}).Where("bulk_batch_id = ?", id).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("request retry duplicated jobs %d %v", count, err)
	}
	request("POST", "/github/bulk-restores", strings.Replace(payload, "-restored", "-changed", 1), ownerToken, 409)
	detail := request("GET", "/github/bulk-restores/"+id, "", viewerToken, 200)
	var batch githubbackup.BulkRestoreBatch
	if err := json.Unmarshal(detail.Body.Bytes(), &batch); err != nil || len(batch.Items) != 1 || batch.Items[0].Status != "pending" {
		t.Fatalf("batch result %+v %v", batch, err)
	}
	if strings.Contains(detail.Body.String(), "bulk_request_hash") || strings.Contains(detail.Body.String(), "bulk_org_id") {
		t.Fatal("internal request metadata leaked")
	}
	request("GET", "/github/bulk-restores/"+id, "", otherToken, 404)
	foreign := request("GET", "/github/bulk-restores", "", otherToken, 200)
	if strings.Contains(foreign.Body.String(), id) {
		t.Fatal("tenant history leak")
	}
	request("DELETE", "/github/installations/"+installation.ID, "", ownerToken, 409)
}
