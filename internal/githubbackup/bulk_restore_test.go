package githubbackup

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

func TestBulkRestoreInputValidation(t *testing.T) {
	service := New(nil, "", "")
	for _, input := range []BulkRestoreInput{
		{}, {RequestID: uuid.NewString()},
		{RequestID: uuid.NewString(), RepositoryIDs: []string{"a", "a"}},
		{RequestID: uuid.NewString(), RepositoryIDs: []string{""}},
		{RequestID: uuid.NewString(), RepositoryIDs: make([]string, 101)},
		{RequestID: uuid.NewString(), RepositoryIDs: []string{"a"}, Prefix: strings.Repeat("x", 101)},
	} {
		if _, err := service.EnqueueBulkRestore("workspace", input); !errors.Is(err, ErrBulkRequest) {
			t.Fatalf("invalid request reached DB: %+v %v", input, err)
		}
	}
}

func TestPostgresBulkRestore(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	if err := secure.Init(base64.StdEncoding.EncodeToString(make([]byte, 32))); err != nil {
		t.Fatal(err)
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
	org := models.Organization{ID: uuid.NewString(), Name: "Bulk restore"}
	foreignOrg := models.Organization{ID: uuid.NewString(), Name: "Foreign bulk restore"}
	source := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: time.Now().UnixNano(), AccountLogin: "source", AccountType: "Organization", Status: "active"}
	target := source
	target.ID = uuid.NewString()
	target.InstallationID++
	target.AccountLogin = "destination"
	foreign := target
	foreign.ID = uuid.NewString()
	foreign.InstallationID++
	foreign.OrgID = foreignOrg.ID
	foreign.AccountLogin = "foreign"
	personal := source
	personal.ID = uuid.NewString()
	personal.InstallationID += 3
	personal.AccountType = "User"
	personal.AccountLogin = "personal"
	first := models.GitHubRepository{ID: uuid.NewString(), InstallationID: source.ID, GitHubRepoID: 1, FullName: "source/alpha", Private: true}
	second := first
	second.ID = uuid.NewString()
	second.GitHubRepoID = 2
	second.FullName = "source/beta"
	unbacked := first
	unbacked.ID = uuid.NewString()
	unbacked.GitHubRepoID = 3
	unbacked.FullName = "source/no-backup"
	duplicate := first
	duplicate.ID = uuid.NewString()
	duplicate.InstallationID = personal.ID
	duplicate.GitHubRepoID = 4
	duplicate.FullName = "personal/ALPHA"
	oldTime, newTime := time.Now().UTC().Add(-48*time.Hour), time.Now().UTC().Add(-time.Hour)
	old := models.GitHubBackupRun{ID: uuid.NewString(), RepositoryID: first.ID, Status: "completed", S3Key: "old.tar.gz", ScheduledFor: oldTime, CompletedAt: &oldTime}
	latest := old
	latest.ID = uuid.NewString()
	latest.S3Key = "latest.tar.gz"
	latest.ScheduledFor = newTime
	latest.CompletedAt = &newTime
	secondSnapshot := latest
	secondSnapshot.ID = uuid.NewString()
	secondSnapshot.RepositoryID = second.ID
	duplicateSnapshot := latest
	duplicateSnapshot.ID = uuid.NewString()
	duplicateSnapshot.RepositoryID = duplicate.ID
	failed := latest
	failed.ID = uuid.NewString()
	failed.Status = "failed"
	failed.ScheduledFor = time.Now()
	noKey := latest
	noKey.ID = uuid.NewString()
	noKey.RepositoryID = unbacked.ID
	noKey.S3Key = ""
	destination := models.GitHubStorageDestination{ID: uuid.NewString(), OrgID: org.ID, InstallationID: source.ID, Bucket: "source-backups", Region: "eu-west-2",
		AuthType: "access_keys", AccessKeyID: "test", SecretAccessKey: "test", Prefix: "vaultpulse"}
	personalStorage := destination
	personalStorage.ID = uuid.NewString()
	personalStorage.InstallationID = personal.ID
	for _, item := range []any{&org, &foreignOrg, &source, &target, &foreign, &personal, &first, &second, &unbacked, &duplicate,
		&old, &latest, &secondSnapshot, &duplicateSnapshot, &failed, &noKey, &destination, &personalStorage} {
		if err := tx.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Model(&first).Update("available", false).Error; err != nil {
		t.Fatal(err)
	}
	service := New(tx, "", "")
	candidates, err := service.BulkRestoreCandidates(org.ID)
	if err != nil || len(candidates) != 3 {
		t.Fatalf("candidates %+v %v", candidates, err)
	}
	if err := tx.Model(&source).Update("status", "suspended").Error; err != nil {
		t.Fatal(err)
	}
	pausedCandidates, err := service.BulkRestoreCandidates(org.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range pausedCandidates {
		if candidate.InstallationID == source.ID && candidate.CanRestore {
			t.Fatal("inactive source offered for restore")
		}
	}
	if err := tx.Model(&source).Update("status", "active").Error; err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		if !candidate.CanRestore {
			t.Fatalf("disabled/unavailable source history should remain restorable %+v", candidate)
		}
		if candidate.RepositoryID == first.ID && candidate.BackupRunID != latest.ID {
			t.Fatal("did not select latest usable successful snapshot")
		}
	}
	if list, err := service.BulkRestoreCandidates(foreignOrg.ID); err != nil || len(list) != 0 {
		t.Fatalf("tenant candidate leak %+v %v", list, err)
	}
	input := BulkRestoreInput{RequestID: uuid.NewString(), RepositoryIDs: []string{first.ID, second.ID}, TargetInstallationID: target.ID, Suffix: "-restored"}
	expectRejected := func(change func(*BulkRestoreInput), want error) {
		t.Helper()
		bad := input
		bad.RequestID = uuid.NewString()
		change(&bad)
		if _, err := service.EnqueueBulkRestore(org.ID, bad); !errors.Is(err, want) {
			t.Fatalf("rejection %v want %v", err, want)
		}
	}
	expectRejected(func(v *BulkRestoreInput) { v.RepositoryIDs = []string{unbacked.ID} }, gorm.ErrRecordNotFound)
	expectRejected(func(v *BulkRestoreInput) { v.TargetInstallationID = foreign.ID }, gorm.ErrRecordNotFound)
	expectRejected(func(v *BulkRestoreInput) { v.TargetInstallationID = personal.ID }, ErrBulkRequest)
	expectRejected(func(v *BulkRestoreInput) { v.Prefix = "../" }, ErrBulkRequest)
	expectRejected(func(v *BulkRestoreInput) { v.Suffix = ".git" }, ErrBulkRequest)
	expectRejected(func(v *BulkRestoreInput) { v.Prefix = strings.Repeat("x", 100) }, ErrBulkRequest)
	expectRejected(func(v *BulkRestoreInput) { v.RepositoryIDs = []string{first.ID, duplicate.ID} }, ErrBulkRequest)
	if err := tx.Model(&target).Update("status", "suspended").Error; err != nil {
		t.Fatal(err)
	}
	expectRejected(func(v *BulkRestoreInput) {}, ErrBulkRequest)
	if err := tx.Model(&target).Update("status", "active").Error; err != nil {
		t.Fatal(err)
	}
	batch, err := service.EnqueueBulkRestore(org.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Items) != 2 {
		t.Fatalf("items %+v", batch)
	}
	for _, item := range batch.Items {
		if item.BulkSourceFullName == first.FullName && item.BackupRunID != latest.ID {
			t.Fatal("snapshot not pinned")
		}
	}
	// A retry after a newer backup must retrieve the same pinned batch.
	newer := latest
	newer.ID = uuid.NewString()
	newer.ScheduledFor = time.Now()
	now := time.Now().UTC()
	newer.CompletedAt = &now
	if err := tx.Create(&newer).Error; err != nil {
		t.Fatal(err)
	}
	retry := input
	retry.RepositoryIDs = []string{second.ID, first.ID}
	replayed, err := service.EnqueueBulkRestore(org.ID, retry)
	if err != nil || replayed.Items[0].ID != batch.Items[0].ID {
		t.Fatalf("idempotency %+v %v", replayed, err)
	}
	retry.Suffix = "-other"
	if _, err := service.EnqueueBulkRestore(org.ID, retry); !errors.Is(err, ErrBulkConflict) {
		t.Fatalf("changed request reused ID: %v", err)
	}
	expectRejected(func(v *BulkRestoreInput) {}, ErrBulkConflict)
	if _, err := service.BulkRestoreBatch(foreignOrg.ID, input.RequestID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("tenant batch leak %v", err)
	}
	list, err := service.ListBulkRestoreBatches(org.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("history %+v %v", list, err)
	}
	for _, id := range []string{source.ID, target.ID} {
		runs, err := service.ListRestores(org.ID, id, 50)
		if err != nil || len(runs) != 2 || runs[0].TargetFullName == "" || runs[0].TargetInstallationID != target.ID {
			t.Fatalf("pending history %+v %v", runs, err)
		}
		if err := RemoveInstallation(tx, org.ID, id); !errors.Is(err, ErrInstallationBusy) {
			t.Fatalf("removed pending batch connection %v", err)
		}
	}
	same := input
	same.RequestID = uuid.NewString()
	same.TargetInstallationID = source.ID
	same.Suffix = "-same"
	same.RepositoryIDs = []string{first.ID}
	sameBatch, err := service.EnqueueBulkRestore(org.ID, same)
	if err != nil {
		t.Fatalf("same organization rejected %v", err)
	}
	// Make this a stale interrupted creation: never blindly repeat a POST.
	stale := time.Now().Add(-4 * time.Hour)
	if err := tx.Model(&models.GitHubRestoreRun{}).Where("id = ?", sameBatch.Items[0].ID).
		Updates(map[string]any{"status": "running", "started_at": stale, "created_at": stale}).Error; err != nil {
		t.Fatal(err)
	}
	service.processPendingRestores(context.Background())
	interrupted, err := service.BulkRestoreBatch(org.ID, same.RequestID)
	if err != nil || interrupted.Items[0].Status != "failed" || !strings.Contains(interrupted.Items[0].ErrorMessage, "interrupted") {
		t.Fatalf("unsafe creation retry %+v %v", interrupted, err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	service.appID = "123"
	service.appPrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	root := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(realGit, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	work := filepath.Join(root, "work")
	archiveRoot := filepath.Join(root, "archive")
	if err := os.Mkdir(archiveRoot, 0700); err != nil {
		t.Fatal(err)
	}
	git("init", "-b", "main", work)
	git("-C", work, "config", "user.name", "Bulk fixture")
	git("-C", work, "config", "user.email", "fixture@example.com")
	if err := os.WriteFile(filepath.Join(work, "README"), []byte("bulk restore fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("-C", work, "add", "README")
	git("-C", work, "commit", "-m", "snapshot")
	git("-C", work, "tag", "v1")
	git("-C", work, "branch", "feature")
	git("clone", "--bare", work, filepath.Join(archiveRoot, "repository.git"))
	if err := os.WriteFile(filepath.Join(archiveRoot, "repository-settings.json"), []byte(`{"repository":{"private":true},"default_branch":"main"}`), 0600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(root, "snapshot.tar.gz")
	if err := createArchive(context.Background(), archiveRoot, archivePath); err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	targetBare := filepath.Join(root, "target.git")
	git("init", "--bare", targetBare)
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	// Exercise real archive extraction and ref pushes, replacing only Git's
	// network destination. No production credential or GitHub repo is used.
	wrapper := "#!/bin/sh\nexec \"$TEST_BULK_REAL_GIT\" -c safe.bareRepository=all -c protocol.file.allow=always -c \"url.$TEST_BULK_TARGET.insteadOf=https://github.com/destination/alpha-restored.git\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_BULK_REAL_GIT", realGit)
	t.Setenv("TEST_BULK_TARGET", targetBare)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	created := []string{}
	http.DefaultTransport = restoreTransport(func(r *http.Request) (*http.Response, error) {
		status, body := 200, ""
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			body = `{"token":"synthetic-test-token","expires_at":"2099-01-01T00:00:00Z"}`
		case r.URL.Path == "/orgs/destination/repos":
			var payload struct {
				Name     string `json:"name"`
				Private  bool   `json:"private"`
				AutoInit bool   `json:"auto_init"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			created = append(created, payload.Name)
			if !payload.Private || payload.AutoInit {
				t.Error("bulk restore must create private, empty repositories")
			}
			if payload.Name == "beta-restored" {
				status = 422
				body = `{"message":"Validation Failed","errors":[{"message":"name already exists on this account"}]}`
			} else {
				body = `{"id":100,"full_name":"destination/alpha-restored","private":true,"size":0,"default_branch":"main"}`
			}
		case r.URL.Path == "/repos/destination/alpha-restored":
			body = `{"id":100,"full_name":"destination/alpha-restored","private":true,"size":0,"default_branch":"main"}`
		default:
			return nil, fmt.Errorf("unexpected GitHub request %s", r.URL)
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "latest.tar.gz") {
			t.Errorf("worker used unpinned snapshot %s", r.URL)
		}
		w.Write(archive)
	}))
	defer s3Server.Close()
	t.Setenv("AWS_ENDPOINT_URL_S3", s3Server.URL)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	service.processPendingRestores(context.Background())
	service.processPendingRestores(context.Background())
	finished, err := service.BulkRestoreBatch(org.ID, input.RequestID)
	if err != nil || len(created) != 2 {
		t.Fatalf("independent jobs did not run %+v %v created=%v", finished, err, created)
	}
	for _, item := range finished.Items {
		if strings.Contains(item.BulkSourceFullName, "beta") && (item.Status != "failed" || !strings.Contains(item.ErrorMessage, "already exists")) {
			t.Fatalf("missing collision details %+v", item)
		}
		if strings.Contains(item.BulkSourceFullName, "alpha") && (item.TargetRepositoryID == "" || item.Status != "completed") {
			t.Fatalf("failed to persist creation before restore %+v", item)
		}
		for _, ref := range []string{"refs/heads/main", "refs/heads/feature", "refs/tags/v1"} {
			if git("-C", work, "rev-parse", ref) != git("--git-dir", targetBare, "rev-parse", ref) {
				t.Fatalf("ref not restored %s", ref)
			}
		}
	}
	service.processPendingRestores(context.Background())
	if len(created) != 2 {
		t.Fatal("terminal batch recreated repositories")
	}
	// A suspended destination is rechecked at worker time before creation.
	late := input
	late.RequestID = uuid.NewString()
	late.Suffix = "-after-suspension"
	late.RepositoryIDs = []string{first.ID}
	lateBatch, err := service.EnqueueBulkRestore(org.ID, late)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&target).Update("status", "suspended").Error; err != nil {
		t.Fatal(err)
	}
	service.processPendingRestores(context.Background())
	result, err := service.BulkRestoreBatch(org.ID, lateBatch.ID)
	if err != nil || result.Items[0].Status != "failed" || len(created) != 2 {
		t.Fatalf("worker bypassed suspended destination %+v %v", result, err)
	}
}
