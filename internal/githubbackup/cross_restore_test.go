package githubbackup

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/githubapp"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type restoreTransport func(*http.Request) (*http.Response, error)

func (transport restoreTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return transport(r)
}

func TestPostgresCrossAccountRestore(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Organization{}, &models.GitHubInstallation{}, &models.GitHubRepository{},
		&models.GitHubBackupRun{}, &models.GitHubRestoreRun{}, &models.GitHubStorageDestination{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	org := models.Organization{ID: uuid.NewString(), Name: "cross restore"}
	otherOrg := models.Organization{ID: uuid.NewString(), Name: "other tenant"}
	source := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstalledByUserID: "test", InstallationID: time.Now().UnixNano(), AccountType: "Organization", AccountLogin: "source", Status: "active"}
	target := source
	target.ID = uuid.NewString()
	target.InstallationID++
	target.AccountLogin = "destination"
	foreign := target
	foreign.ID = uuid.NewString()
	foreign.InstallationID++
	foreign.OrgID = otherOrg.ID
	foreign.AccountLogin = "foreign"
	sourceRepo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: source.ID, GitHubRepoID: 1, FullName: "source/repo", Private: true, Available: true}
	targetRepo := models.GitHubRepository{ID: uuid.NewString(), InstallationID: target.ID, GitHubRepoID: 2, FullName: "destination/empty", Private: true, Available: true}
	foreignRepo := targetRepo
	foreignRepo.ID = uuid.NewString()
	foreignRepo.InstallationID = foreign.ID
	foreignRepo.FullName = "foreign/empty"
	backup := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: sourceRepo.ID, Status: "completed", S3Key: "source-snapshot.tar.gz", ScheduledFor: time.Now()}
	storage := models.GitHubStorageDestination{ID: uuid.NewString(), InstallationID: source.ID, OrgID: org.ID, Bucket: "source-only-backups", Region: "eu-west-2", RoleARN: "arn:aws:iam::123456789012:role/source-backups"}
	for _, item := range []any{&org, &otherOrg, &source, &target, &foreign, &sourceRepo, &targetRepo, &foreignRepo, &backup, &storage} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	service := New(tx, "", "")
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, foreignRepo.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("cross-tenant target accepted: %v", err)
	}
	if _, err := service.EnqueueRestore(otherOrg.ID, source.ID, backup.ID, targetRepo.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("cross-tenant source accepted: %v", err)
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, sourceRepo.ID); err == nil {
		t.Fatal("same repository accepted")
	}
	if err := tx.Model(&targetRepo).Update("private", false).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, targetRepo.ID); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("private-to-public accepted: %v", err)
	}
	if err := tx.Model(&targetRepo).Updates(map[string]any{"private": true, "size_kb": 10}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, targetRepo.ID); !errors.Is(err, ErrRestoreTargetNotEmpty) {
		t.Fatalf("nonempty accepted: %v", err)
	}
	if err := tx.Model(&targetRepo).Update("size_kb", 0).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&target).Update("status", "suspended").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, targetRepo.ID); err == nil {
		t.Fatal("suspended destination accepted")
	}
	if err := tx.Model(&target).Update("status", "active").Error; err != nil {
		t.Fatal(err)
	}
	run, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, targetRepo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, targetRepo.ID); !errors.Is(err, ErrRestoreAlreadyActive) {
		t.Fatalf("duplicate accepted: %v", err)
	}
	for _, id := range []string{source.ID, target.ID} {
		runs, err := service.ListRestores(org.ID, id, 10)
		if err != nil || len(runs) != 1 || runs[0].TargetFullName != targetRepo.FullName || runs[0].SourceInstallationID != source.ID || runs[0].TargetInstallationID != target.ID {
			t.Fatalf("history for %s: %+v %v", id, runs, err)
		}
	}
	if runs, err := service.ListRestores(otherOrg.ID, source.ID, 10); err != nil || len(runs) != 0 {
		t.Fatalf("cross tenant history leak: %+v %v", runs, err)
	}
	// Worker must reject access changes after a restore was queued.
	if err := tx.Model(&target).Update("status", "suspended").Error; err != nil {
		t.Fatal(err)
	}
	if err := service.runRestore(context.Background(), run); err == nil || !strings.Contains(err.Error(), "active") {
		t.Fatalf("worker accepted suspended target: %v", err)
	}
	if err := tx.Model(&target).Update("status", "active").Error; err != nil {
		t.Fatal(err)
	}
	foreignRun := *run
	foreignRun.TargetRepositoryID = foreignRepo.ID
	if err := service.runRestore(context.Background(), &foreignRun); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("worker accepted foreign target: %v", err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	service.appID = "123"
	service.appPrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	tokenCalls := 0
	http.DefaultTransport = restoreTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected network request: %s", r.URL)
		}
		status, body := 200, `{}`
		switch r.URL.Path {
		case fmt.Sprintf("/app/installations/%d/access_tokens", target.InstallationID):
			tokenCalls++
			body = `{"token":"destination-token","expires_at":"2099-01-01T00:00:00Z"}`
		case "/orgs/destination/repos":
			var request struct {
				Name     string `json:"name"`
				Private  bool   `json:"private"`
				AutoInit bool   `json:"auto_init"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}
			if !request.Private || request.AutoInit || request.Name != "restored" {
				t.Fatalf("unsafe create request: %+v", request)
			}
			if r.Header.Get("Authorization") != "Bearer destination-token" {
				t.Fatal("wrong destination credentials")
			}
			status = 201
			body = `{"id":3,"full_name":"destination/restored","private":true,"size":0,"default_branch":"main"}`
		case "/repos/destination/empty":
			if r.Header.Get("Authorization") != "Bearer destination-token" {
				t.Fatal("wrong destination credentials")
			}
			body = `{"id":2,"full_name":"destination/empty","private":true,"size":0}`
		default:
			return nil, fmt.Errorf("unexpected GitHub request: %s", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	created, err := service.CreateRestoreTarget(context.Background(), org.ID, source.ID, backup.ID, "restored", false, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if created.InstallationID != target.ID || !created.Private || tokenCalls != 2 {
		t.Fatalf("incorrect cross-account creation: %+v, tokens=%d", created, tokenCalls)
	}
	if _, err := service.CreateRestoreTarget(context.Background(), org.ID, source.ID, backup.ID, "restored", false, foreign.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("created cross tenant: %v", err)
	}
	if err := tx.Model(&target).Update("account_type", "User").Error; err != nil {
		t.Fatal(err)
	}
	callsBeforePersonalCreate := tokenCalls
	if _, err := service.CreateRestoreTarget(context.Background(), org.ID, source.ID, backup.ID, "personal-restored", true, target.ID); !errors.Is(err, githubapp.ErrPersonalRepositoryCreation) {
		t.Fatalf("personal repository creation not rejected with guidance: %v", err)
	}
	if tokenCalls != callsBeforePersonalCreate {
		t.Fatal("personal repository creation reached GitHub")
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, created.ID); err != nil {
		t.Fatalf("personal empty-repository restore rejected: %v", err)
	}
	// Stop at the archive boundary: verify the worker reads source S3 using
	// the source role, while its GitHub token belongs to the destination.
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	var readSource, assumedSource bool
	awsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "source-backups") {
				t.Errorf("wrong S3 role: %s", body)
			}
			assumedSource = true
			w.Header().Set("Content-Type", "text/xml")
			fmt.Fprint(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>test</AccessKeyId><SecretAccessKey>test</SecretAccessKey><SessionToken>test</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`)
			return
		}
		if r.URL.Path != "/source-only-backups/source-snapshot.tar.gz" {
			t.Errorf("wrong backup download: %s", r.URL)
		}
		readSource = true
		fmt.Fprint(w, "invalid-archive-test")
	}))
	defer awsServer.Close()
	t.Setenv("AWS_ENDPOINT_URL_STS", awsServer.URL)
	t.Setenv("AWS_ENDPOINT_URL_S3", awsServer.URL)
	err = service.runRestore(context.Background(), run)
	if err == nil || !readSource || !assumedSource || tokenCalls != 3 {
		t.Fatalf("worker source/destination routing: err=%v source=%t role=%t tokens=%d", err, readSource, assumedSource, tokenCalls)
	}
	if !strings.Contains(err.Error(), "gzip") {
		t.Fatalf("worker did not reach archive validation: %v", err)
	}
	// Removal already treats both source and target as dependencies.
	if err := tx.Model(run).Update("status", "running").Error; err != nil {
		t.Fatal(err)
	}
	if err := RemoveInstallation(tx, org.ID, source.ID); !errors.Is(err, ErrInstallationBusy) {
		t.Fatalf("source removed during restore: %v", err)
	}
	if err := RemoveInstallation(tx, org.ID, target.ID); !errors.Is(err, ErrInstallationBusy) {
		t.Fatalf("target removed during restore: %v", err)
	}
	sameAccountTarget := targetRepo
	sameAccountTarget.ID = uuid.NewString()
	sameAccountTarget.InstallationID = source.ID
	sameAccountTarget.GitHubRepoID = 4
	sameAccountTarget.FullName = "source/empty"
	if err := tx.Create(&sameAccountTarget).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := service.EnqueueRestore(org.ID, source.ID, backup.ID, sameAccountTarget.ID); err != nil {
		t.Fatalf("same-account restore regressed: %v", err)
	}
}
