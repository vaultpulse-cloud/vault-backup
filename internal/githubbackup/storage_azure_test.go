package githubbackup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/google/uuid"
	database "github.com/kamilczarnecki/cloudbackup/internal/db"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/secure"
)

func azureTestDestination() models.GitHubStorageDestination {
	return models.GitHubStorageDestination{
		Provider: "azure", AuthType: "client_secret", AzureAccount: "testaccount", AzureContainer: "backups",
		AzureTenantID: "11111111-1111-4111-8111-111111111111", AzureClientID: "22222222-2222-4222-8222-222222222222",
		AzureClientSecret: secure.EncryptedString("synthetic-client-secret"), Prefix: "vaultpulse", RetentionDays: 30,
	}
}

func azureTestInput() DestinationInput {
	d := azureTestDestination()
	return DestinationInput{Provider: d.Provider, AuthType: d.AuthType, AzureAccount: d.AzureAccount, AzureContainer: d.AzureContainer,
		AzureTenantID: d.AzureTenantID, AzureClientID: d.AzureClientID, AzureClientSecret: d.AzureClientSecret.String(), Prefix: d.Prefix}
}

func TestAzureDestinationConfiguration(t *testing.T) {
	azure := azureTestDestination()
	view := DestinationResponse(&azure)
	if !view.Configured || !view.HasAzureClientSecret || view.Provider != "azure" || view.HasAccessKeys {
		t.Fatalf("invalid Azure destination view: %+v", view)
	}
	for _, value := range []any{azure, view} {
		data, err := json.Marshal(value)
		if err != nil || strings.Contains(string(data), azure.AzureClientSecret.String()) || strings.Contains(string(data), `"azure_client_secret"`) {
			t.Fatalf("client secret exposed in JSON: %s, %v", data, err)
		}
	}
	input := azureTestInput()
	s3Destination := models.GitHubStorageDestination{Bucket: "test-bucket", Region: "eu-west-2", RoleARN: "arn:aws:iam::123456789012:role/test",
		AccessKeyID: "old-key", SecretAccessKey: "old-secret"}
	candidate, err := destinationCandidate(&s3Destination, input)
	if err != nil || candidate.Bucket != "" || candidate.Region != "" || candidate.RoleARN != "" || candidate.AccessKeyID != "" || candidate.SecretAccessKey != "" {
		t.Fatalf("Azure switch retained AWS configuration: %+v, %v", DestinationResponse(&candidate), err)
	}
	input.AzureClientSecret = ""
	candidate, err = destinationCandidate(&azure, input)
	if err != nil || candidate.AzureClientSecret != azure.AzureClientSecret {
		t.Fatalf("blank secret did not retain credentials: %v", err)
	}
	input.AzureClientID = uuid.NewString()
	if _, err := destinationCandidate(&azure, input); err == nil {
		t.Fatal("changed identity accepted without replacement secret")
	}
	tests := []struct {
		name string
		edit func(*DestinationInput)
	}{
		{"custom endpoint", func(i *DestinationInput) { i.AzureAccount = "https://localhost" }},
		{"uppercase account", func(i *DestinationInput) { i.AzureAccount = "Testaccount" }},
		{"invalid container", func(i *DestinationInput) { i.AzureContainer = "back--ups" }},
		{"path container", func(i *DestinationInput) { i.AzureContainer = "backups/other" }},
		{"invalid tenant", func(i *DestinationInput) { i.AzureTenantID = "common" }},
		{"nil client ID", func(i *DestinationInput) { i.AzureClientID = uuid.Nil.String() }},
		{"cross provider fields", func(i *DestinationInput) { i.Bucket = "test-bucket" }},
		{"wrong auth", func(i *DestinationInput) { i.AuthType = "role" }},
		{"blank new secret", func(i *DestinationInput) { i.AzureClientSecret = "" }},
		{"whitespace secret", func(i *DestinationInput) { i.AzureClientSecret = "   " }},
		{"bad prefix", func(i *DestinationInput) { i.Prefix = "../other" }},
		{"unknown provider", func(i *DestinationInput) { i.Provider = "custom" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			i := azureTestInput()
			tc.edit(&i)
			if _, err := destinationCandidate(&models.GitHubStorageDestination{}, i); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	s3Input := DestinationInput{Provider: "s3", Bucket: "test-bucket", Region: "eu-west-2", RoleARN: "arn:aws:iam::123456789012:role/test"}
	candidate, err = destinationCandidate(&azure, s3Input)
	if err != nil || candidate.AzureClientSecret != "" || candidate.AzureAccount != "" || candidate.AzureTenantID != "" || candidate.AzureClientID != "" {
		t.Fatalf("S3 switch retained Azure credentials: %v", err)
	}
	if !DestinationResponse(&candidate).Configured || DestinationResponse(&candidate).Provider != "s3" {
		t.Fatal("legacy role configuration no longer supported")
	}
	for _, provider := range []string{"", "s3"} {
		s3Destination.Provider = provider
		if !DestinationResponse(&s3Destination).Configured {
			t.Fatal("legacy S3 destination rejected")
		}
	}
	redacted := redactStorageError(fmt.Errorf("denied secret %s", azure.AzureClientSecret), &azure)
	if strings.Contains(redacted.Error(), azure.AzureClientSecret.String()) || !strings.Contains(redacted.Error(), "[REDACTED]") {
		t.Fatal("Azure error exposed client secret")
	}
}

type azureTestCredential struct{}

func (azureTestCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "synthetic-test-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func testAzureStorage(t *testing.T, handler http.HandlerFunc) *azureArchiveStorage {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-test-token" {
			t.Errorf("Azure request did not use the scoped Entra token")
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := azblob.NewClient(server.URL, azureTestCredential{}, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: server.Client(), Retry: policy.RetryOptions{MaxRetries: -1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	destination := azureTestDestination()
	return &azureArchiveStorage{client: client, destination: &destination}
}

func TestAzureArchiveUploadDownload(t *testing.T) {
	data := "synthetic archive content"
	uploaded := false
	storage := testAzureStorage(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backups/vaultpulse/github/test/archive.tar.gz" {
			t.Errorf("incorrect archive path: %s", r.URL.Path)
		}
		switch r.Method {
		case "PUT":
			got, err := io.ReadAll(r.Body)
			if err != nil || string(got) != data {
				t.Errorf("upload content mismatch: %v", err)
			}
			if r.Header.Get("x-ms-meta-vaultpulse_backup_id") != "run-id" || r.Header.Get("x-ms-blob-content-type") != "application/gzip" {
				t.Errorf("missing Azure metadata/content type: %v", r.Header)
			}
			uploaded = true
			w.WriteHeader(http.StatusCreated)
		case "GET":
			fmt.Fprint(w, data)
		default:
			t.Errorf("unexpected method: %s", r.Method)
		}
	})
	filePath := filepath.Join(t.TempDir(), "archive.tar.gz")
	if err := os.WriteFile(filePath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filePath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	key := "vaultpulse/github/test/archive.tar.gz"
	if err := storage.Upload(context.Background(), key, file, int64(len(data)), map[string]string{"vaultpulse-backup-id": "run-id"}); err != nil {
		t.Fatal(err)
	}
	body, err := storage.Download(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	if err != nil || string(got) != data || !uploaded {
		t.Fatalf("archive round trip failed: %s, %v", got, err)
	}
}

func TestAzureProbeValidation(t *testing.T) {
	for _, mode := range []string{"ok", "list denied", "read denied", "content mismatch", "cleanup denied"} {
		t.Run(mode, func(t *testing.T) {
			deleted, listed, read := false, false, false
			key := ""
			storage := testAzureStorage(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				if r.Method == "PUT" {
					key = r.URL.Path
					w.Header().Set("x-ms-version-id", "probe-version")
					w.WriteHeader(201)
				} else if r.Method == "DELETE" {
					deleted = true
					if r.URL.Query().Get("versionid") != "probe-version" || r.URL.Path != key {
						t.Errorf("probe cleanup did not target uploaded exact version: %s", r.URL)
					}
					if mode == "cleanup denied" {
						w.WriteHeader(403)
						fmt.Fprint(w, `<Error><Code>AuthorizationPermissionMismatch</Code><Message>Denied</Message></Error>`)
					} else {
						w.WriteHeader(202)
					}
				} else if r.URL.Query().Get("comp") == "list" {
					listed = true
					if mode == "list denied" {
						w.WriteHeader(403)
						fmt.Fprint(w, `<Error><Code>AuthorizationPermissionMismatch</Code><Message>Denied</Message></Error>`)
					} else {
						fmt.Fprint(w, `<EnumerationResults><Blobs></Blobs><NextMarker></NextMarker></EnumerationResults>`)
					}
				} else {
					read = true
					switch mode {
					case "read denied":
						w.WriteHeader(403)
						fmt.Fprint(w, `<Error><Code>AuthorizationPermissionMismatch</Code><Message>Denied</Message></Error>`)
					case "content mismatch":
						fmt.Fprint(w, "wrong")
					default:
						fmt.Fprint(w, "Vault Backup Azure Blob destination check")
					}
				}
			})
			err := storage.Validate(context.Background())
			if (err == nil) != (mode == "ok") || !listed || !read || !deleted {
				t.Fatalf("probe result %v; list/read/delete %t/%t/%t", err, listed, read, deleted)
			}
		})
	}
}

func TestAzureRetentionVersionsAndSnapshots(t *testing.T) {
	old := time.Now().UTC().Add(-45 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-time.Hour)
	name := "vaultpulse/github/team/team--repo/old.tar.gz"
	deleted := []string{}
	pages := 0
	storage := testAzureStorage(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			deleted = append(deleted, r.URL.Query().Get("snapshot")+r.URL.Query().Get("versionid"))
			if r.URL.Query().Get("deletesnapshots") != "" || r.Header.Get("x-ms-delete-snapshots") != "" {
				t.Error("retention must not delete newer snapshots implicitly")
			}

			w.WriteHeader(202)
			return
		}
		pages++
		if r.URL.Query().Get("prefix") != "vaultpulse/github/team/team--repo/" {
			t.Errorf("retention is not repository scoped: %s", r.URL)
		}
		if !strings.Contains(r.URL.Query().Get("include"), "versions") || !strings.Contains(r.URL.Query().Get("include"), "snapshots") {
			t.Error("versions/snapshots omitted")
		}
		w.Header().Set("Content-Type", "application/xml")
		if pages == 1 {
			fmt.Fprintf(w, `<EnumerationResults><Blobs><Blob><Name>%s</Name><Properties><Last-Modified>%s</Last-Modified></Properties></Blob></Blobs><NextMarker>next</NextMarker></EnumerationResults>`, name, old.Format(http.TimeFormat))
		} else {
			if r.URL.Query().Get("marker") != "next" {
				t.Error("retention did not paginate")
			}
			fmt.Fprintf(w, `<EnumerationResults><Blobs>
				<Blob><Name>%s</Name><VersionId>old-version</VersionId><Properties><Last-Modified>%s</Last-Modified></Properties></Blob>
				<Blob><Name>%s</Name><VersionId>recent-version</VersionId><Properties><Last-Modified>%s</Last-Modified></Properties></Blob>
				<Blob><Name>%s</Name><Snapshot>%s</Snapshot><Properties><Last-Modified>%s</Last-Modified></Properties></Blob>
				<Blob><Name>%s</Name><Snapshot>%s</Snapshot><Properties><Last-Modified>%s</Last-Modified></Properties></Blob>
				</Blobs><NextMarker></NextMarker></EnumerationResults>`,
				name, old.Format(http.TimeFormat), name, recent.Format(http.TimeFormat),
				name, old.Format(time.RFC3339Nano), old.Format(http.TimeFormat),
				name, recent.Format(time.RFC3339Nano), old.Format(http.TimeFormat))
		}
	})
	if err := storage.Prune(context.Background(), "team", "team/repo"); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 3 || deleted[0] != "old-version" || deleted[1] != old.Format(time.RFC3339Nano) || deleted[2] != "" || pages != 2 {
		t.Fatalf("wrong retention deletion/order: %v, pages %d", deleted, pages)
	}
}

func TestPostgresAzureStorageEvidenceAndLocationGuard(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	if err := secure.Init("nZISoUCR06COqupbSKIqmg0Q/szDpXINKHXAfxm5tW4="); err != nil {
		t.Fatal(err)
	}
	db, err := database.Init(dsn)
	if err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	now := time.Now().UTC()
	org := models.Organization{ID: uuid.NewString(), Name: "Azure test"}
	installation := models.GitHubInstallation{ID: uuid.NewString(), OrgID: org.ID, InstallationID: now.UnixNano(), AccountLogin: "azure-team", AccountType: "Organization", Status: "active"}
	repository := models.GitHubRepository{ID: uuid.NewString(), InstallationID: installation.ID, GitHubRepoID: now.UnixNano(), FullName: "azure-team/repo", BackupEnabled: true, Available: true}
	destination := azureTestDestination()
	destination.ID, destination.OrgID, destination.InstallationID = uuid.NewString(), org.ID, installation.ID
	passed := true
	destination.LastTestAt, destination.LastTestPassed = &now, &passed
	for _, value := range []any{&org, &installation, &repository, &destination} {
		if err := tx.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	var ciphertext string
	if err := tx.Table("git_hub_storage_destinations").Select("azure_client_secret").Where("id = ?", destination.ID).Scan(&ciphertext).Error; err != nil {
		t.Fatal(err)
	}
	if ciphertext == "" || strings.Contains(ciphertext, destination.AzureClientSecret.String()) {
		t.Fatal("Azure client secret was not encrypted at rest")
	}
	var stored models.GitHubStorageDestination
	if err := tx.First(&stored, "id = ?", destination.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.AzureClientSecret != destination.AzureClientSecret {
		t.Fatal("Azure secret did not survive encrypted database round trip")
	}
	if err := lockConfiguredDestination(tx, org.ID, installation.ID); err != nil {
		t.Fatal(err)
	}
	overview, err := BuildOverview(tx, org.ID, now)
	if err != nil || len(overview.Installations) != 1 || !overview.Installations[0].StorageConfigured ||
		overview.Installations[0].Provider != "azure" || overview.Installations[0].AzureContainer != "backups" {
		t.Fatalf("Azure overview not configured: %+v, %v", overview, err)
	}
	report, err := GenerateReadiness(tx, org.ID, []string{repository.ID},
		ReadinessPolicy{WindowDays: 30, MaxBackupAgeHours: 26, MinimumRetentionDays: 30, MinimumSuccessRate: 95}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coverage", "retention", "storage_connection"} {
		found := false
		for _, check := range report.Repositories[0].Checks {
			if check.ID == id {
				found = true
				if check.Status != "meets_policy" {
					t.Fatalf("Azure %s not recognized: %+v", id, check)
				}
			}
		}
		if !found {
			t.Fatalf("missing Azure report check: %s", id)
		}
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), destination.AzureClientSecret.String()) || strings.Contains(string(data), ciphertext) {
		t.Fatal("readiness report exposed Azure credentials")
	}
	service := New(tx, "", "")
	service.enqueueScheduledBackups()
	var pending models.GitHubBackupRun
	if err := tx.Where("repository_id = ? AND status = ?", repository.ID, "pending").First(&pending).Error; err != nil {
		t.Fatalf("Azure destination not scheduled: %v", err)
	}
	for _, status := range []string{"pending", "running", "completed"} {
		key := ""
		if status == "completed" {
			key = "vaultpulse/github/azure-team/azure-team--repo/archive.tar.gz"
		}
		if err := tx.Model(&pending).Updates(map[string]any{"status": status, "s3_key": key}).Error; err != nil {
			t.Fatal(err)
		}
		for _, change := range []string{"provider", "account", "container", "prefix"} {
			t.Run(status+"/"+change, func(t *testing.T) {
				input := azureTestInput()
				switch change {
				case "provider":
					input = DestinationInput{Provider: "s3", AuthType: "role", Bucket: "test-bucket", Region: "eu-west-2", RoleARN: "arn:aws:iam::123456789012:role/test", Prefix: destination.Prefix}
				case "account":
					input.AzureAccount = "otheraccount"
				case "container":
					input.AzureContainer = "other-container"
				case "prefix":
					input.Prefix = "other-prefix"
				}
				err := service.SaveDestination(context.Background(), &stored, input)
				if err == nil || !strings.Contains(err.Error(), "storage location cannot change") {
					t.Fatalf("archive relocation not blocked before network access: %v", err)
				}
			})
		}
	}
	if err := tx.First(&stored, "id = ?", destination.ID).Error; err != nil || stored.AzureAccount != destination.AzureAccount ||
		stored.AzureClientSecret != destination.AzureClientSecret || stored.Provider != "azure" || stored.Prefix != destination.Prefix {
		t.Fatal("rejected location change modified stored destination")
	}
}

func TestAzureRetentionFailures(t *testing.T) {
	for _, mode := range []string{"list denied", "delete denied", "invalid snapshot"} {
		t.Run(mode, func(t *testing.T) {
			storage := testAzureStorage(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				if mode == "list denied" || r.Method == "DELETE" {
					w.WriteHeader(403)
					fmt.Fprint(w, `<Error><Code>AuthorizationPermissionMismatch</Code><Message>Retention denied</Message></Error>`)
					return
				}
				old := time.Now().UTC().Add(-45 * 24 * time.Hour).Format(http.TimeFormat)
				selector := "<VersionId>old-version</VersionId>"
				if mode == "invalid snapshot" {
					selector = "<Snapshot>not-a-timestamp</Snapshot>"
				}
				fmt.Fprintf(w, `<EnumerationResults><Blobs><Blob><Name>archive.tar.gz</Name>%s<Properties><Last-Modified>%s</Last-Modified></Properties></Blob></Blobs></EnumerationResults>`, selector, old)
			})
			if err := storage.Prune(context.Background(), "team", "team/repo"); err == nil {
				t.Fatal("retention failure was silently ignored")
			}
		})
	}
}

func TestAzureProbeCleanupAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deleted := false
	storage := testAzureStorage(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			w.WriteHeader(201)
		case "GET":
			cancel()
			fmt.Fprint(w, `<EnumerationResults><Blobs></Blobs></EnumerationResults>`)
		case "DELETE":
			deleted = true
			if r.URL.Query().Get("versionid") != "" {
				t.Error("unversioned probe cleanup must not invent a version")
			}
			w.WriteHeader(202)
		}
	})
	if err := storage.Validate(ctx); err == nil || !deleted {
		t.Fatalf("canceled validation did not report failure and clean up probe: %v, deleted %t", err, deleted)
	}
}
