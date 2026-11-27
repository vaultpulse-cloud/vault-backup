package githubbackup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/secure"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestPostgresAccessKeyStorage(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	if err := secure.Init("nZISoUCR06COqupbSKIqmg0Q/szDpXINKHXAfxm5tW4="); err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.GitHubInstallation{}, &models.GitHubStorageDestination{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	dest := models.GitHubStorageDestination{ID: uuid.NewString(), InstallationID: uuid.NewString(), OrgID: uuid.NewString(),
		Bucket: "storage-test", Region: "eu-west-2", RoleARN: "arn:aws:iam::123456789012:role/test", Prefix: "vaultpulse", ExternalID: secure.EncryptedString("test-external")}
	installation := models.GitHubInstallation{ID: dest.InstallationID, OrgID: dest.OrgID, InstallationID: time.Now().UnixNano(), Status: "active"}
	if err := tx.Create(&installation).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&dest).Error; err != nil {
		t.Fatal(err)
	}
	service := New(tx, "", "")
	// These are synthetic, deliberately non-working test credentials.
	key, secret := "AKIA0000000000000000", strings.Repeat("a", 40)
	reject := false
	expectedKey := key
	put, list, del, assume, read := 0, 0, 0, 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			assume++
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "test-external") || !strings.Contains(string(body), "role%2Ftest") {
				t.Errorf("missing role/external ID")
			}
			w.Header().Set("Content-Type", "text/xml")
			fmt.Fprint(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>role-test</AccessKeyId><SecretAccessKey>role-secret</SecretAccessKey><SessionToken>role-session</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`)
			return
		}
		if !strings.Contains(r.Header.Get("Authorization"), "Credential="+expectedKey+"/") {
			t.Errorf("wrong S3 signing credential")
		}
		if reject {
			w.WriteHeader(403)
			fmt.Fprintf(w, `<Error><Code>AccessDenied</Code><Message>Denied %s %s</Message></Error>`, expectedKey, secret)
			return
		}
		switch r.Method {
		case "PUT":
			put++
			w.Header().Set("x-amz-version-id", "test-version")
		case "DELETE":
			del++
			if r.URL.Query().Get("versionId") != "test-version" {
				t.Errorf("probe exact version not deleted")
			}
			w.WriteHeader(204)
		case "GET":
			if r.URL.Query().Has("versions") {
				list++
				w.Header().Set("Content-Type", "text/xml")
				fmt.Fprint(w, `<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></ListVersionsResult>`)
			} else {
				read++
				fmt.Fprint(w, "backup-archive")
			}
		default:
			t.Errorf("unexpected request method: %s", r.Method)
		}
	}))
	defer server.Close()
	t.Setenv("AWS_ENDPOINT_URL_S3", server.URL)
	t.Setenv("AWS_ENDPOINT_URL_STS", server.URL)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_ACCESS_KEY_ID", "environment-not-selected")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "environment-not-selected")
	t.Setenv("AWS_SESSION_TOKEN", "")
	input := DestinationInput{Bucket: dest.Bucket, Region: dest.Region, Prefix: dest.Prefix, AuthType: "access_keys", AccessKeyID: key, SecretAccessKey: secret}
	if err := service.SaveDestination(context.Background(), &dest, input); err != nil {
		t.Fatal(err)
	}
	if put != 1 || list != 1 || del != 1 || assume != 0 {
		t.Fatalf("wrong connection validation: %d %d %d %d", put, list, del, assume)
	}
	var raw struct {
		AccessKeyID     string
		SecretAccessKey string
	}
	if err := tx.Table("git_hub_storage_destinations").Select("access_key_id, secret_access_key").Where("id = ?", dest.ID).Scan(&raw).Error; err != nil {
		t.Fatal(err)
	}
	if raw.AccessKeyID == key || raw.SecretAccessKey == secret || raw.AccessKeyID == "" || raw.SecretAccessKey == "" {
		t.Fatal("credentials not encrypted")
	}
	var stored models.GitHubStorageDestination
	if err := tx.First(&stored, "id = ?", dest.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.AccessKeyID.String() != key || stored.SecretAccessKey.String() != secret || stored.RoleARN != "" {
		t.Fatal("encrypted round trip failed")
	}
	if stored.LastTestAt == nil || stored.LastTestPassed == nil || !*stored.LastTestPassed {
		t.Fatal("successful save did not record a passing connection test")
	}
	view := DestinationResponse(&stored)
	if !view.Configured || !view.HasAccessKeys || view.AuthType != "access_keys" {
		t.Fatalf("invalid response state: %+v", view)
	}
	for _, value := range []any{stored, view} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), key) || strings.Contains(string(data), secret) || strings.Contains(string(data), "secret_access_key") {
			t.Fatal("credentials leaked in JSON")
		}
	}
	client, err := newS3Client(context.Background(), &stored)
	if err != nil {
		t.Fatal(err)
	}
	object, err := client.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String(stored.Bucket), Key: aws.String("snapshot")})
	if err != nil {
		t.Fatal(err)
	}
	object.Body.Close()
	if read != 2 || assume != 0 {
		t.Fatal("access-key archive read used wrong authentication")
	}
	input.AccessKeyID, input.SecretAccessKey = "", ""
	input.Prefix = "updated"
	if err := service.SaveDestination(context.Background(), &stored, input); err != nil {
		t.Fatal(err)
	}
	if stored.AccessKeyID.String() != key {
		t.Fatal("blank credentials lost existing keys")
	}
	for _, bad := range []DestinationInput{
		{Bucket: input.Bucket, Region: input.Region, AuthType: "access_keys", AccessKeyID: key},
		{Bucket: input.Bucket, Region: input.Region, AuthType: "access_keys", AccessKeyID: "ASIA0000000000000000", SecretAccessKey: secret},
		{Bucket: input.Bucket, Region: input.Region, AuthType: "invalid"},
		{Bucket: input.Bucket, Region: input.Region, AuthType: "role", RoleARN: "arn:aws:iam::123456789012:role/test", AccessKeyID: key, SecretAccessKey: secret},
		{Bucket: input.Bucket, Region: input.Region, AuthType: "access_keys", RoleARN: "arn:aws:iam::123456789012:role/test"},
	} {
		if err := service.SaveDestination(context.Background(), &stored, bad); err == nil {
			t.Fatalf("invalid auth accepted: %s", bad.AuthType)
		}
	}
	key2, secret2 := "AKIA1111111111111111", strings.Repeat("b", 40)
	input.AccessKeyID, input.SecretAccessKey = key2, secret2
	expectedKey = key2
	reject = true
	secret = secret2
	err = service.SaveDestination(context.Background(), &stored, input)
	if err == nil || strings.Contains(err.Error(), key2) || strings.Contains(err.Error(), secret2) {
		t.Fatal("failed validation did not redact credentials")
	}
	if stored.AccessKeyID.String() != key {
		t.Fatal("failed rotation modified existing credentials")
	}
	unchanged := models.GitHubStorageDestination{}
	if err := tx.First(&unchanged, "id = ?", dest.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unchanged.AccessKeyID.String() != key {
		t.Fatal("failed rotation persisted")
	}
	if unchanged.LastTestAt == nil || stored.LastTestAt == nil || !unchanged.LastTestAt.Equal(stored.LastTestAt.Truncate(time.Microsecond)) || unchanged.LastTestPassed == nil || !*unchanged.LastTestPassed {
		t.Fatal("failed candidate validation changed saved connection-test evidence")
	}
	reject = false
	if err := service.SaveDestination(context.Background(), &stored, input); err != nil {
		t.Fatal(err)
	}
	if stored.AccessKeyID.String() != key2 || stored.SecretAccessKey.String() != secret2 {
		t.Fatal("key rotation failed")
	}
	reject = true
	if _, err := service.ValidateInstallation(context.Background(), stored.OrgID, stored.InstallationID); err == nil || strings.Contains(err.Error(), key2) || strings.Contains(err.Error(), secret2) {
		t.Fatal("failed connection test was not rejected and redacted")
	}
	if err := tx.First(&unchanged, "id = ?", stored.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unchanged.LastTestAt == nil || unchanged.LastTestPassed == nil || *unchanged.LastTestPassed {
		t.Fatal("explicit failed test did not persist failing evidence")
	}
	reject = false
	if _, err := service.ValidateInstallation(context.Background(), stored.OrgID, stored.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err := tx.First(&unchanged, "id = ?", stored.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unchanged.LastTestAt == nil || unchanged.LastTestPassed == nil || !*unchanged.LastTestPassed {
		t.Fatal("successful retest did not persist passing evidence")
	}
	// Switching back to roles must erase stored keys and keep legacy defaults.
	expectedKey = "role-test"
	roleInput := DestinationInput{Bucket: input.Bucket, Region: input.Region, Prefix: input.Prefix, RoleARN: "arn:aws:iam::123456789012:role/test"}
	if err := service.SaveDestination(context.Background(), &stored, roleInput); err != nil {
		t.Fatal(err)
	}
	if stored.AuthType != "role" || stored.AccessKeyID != "" || stored.SecretAccessKey != "" || assume != 1 {
		t.Fatal("role switch failed to clear keys")
	}
	raw.AccessKeyID, raw.SecretAccessKey = "", ""
	if err := tx.Table("git_hub_storage_destinations").Select("COALESCE(access_key_id,'') AS access_key_id, COALESCE(secret_access_key,'') AS secret_access_key").Where("id = ?", stored.ID).Scan(&raw).Error; err != nil {
		t.Fatal(err)
	}
	if raw.AccessKeyID != "" || raw.SecretAccessKey != "" {
		t.Fatal("old keys remain persisted")
	}
	input.AccessKeyID, input.SecretAccessKey = "", ""
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.SaveDestination(ctx, &stored, input); err == nil {
		t.Fatal("switch to keys without credentials accepted")
	}
}

func TestS3RetentionPartialDeleteFailure(t *testing.T) {
	deleted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.Method == "POST" {
			deleted = true
			fmt.Fprint(w, `<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Error><Key>old.tar.gz</Key><VersionId>old-version</VersionId><Code>AccessDenied</Code><Message>Deletion denied</Message></Error></DeleteResult>`)
			return
		}
		old := time.Now().UTC().Add(-45 * 24 * time.Hour).Format(time.RFC3339)
		fmt.Fprintf(w, `<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Version><Key>old.tar.gz</Key><VersionId>old-version</VersionId><LastModified>%s</LastModified></Version><IsTruncated>false</IsTruncated></ListVersionsResult>`, old)
	}))
	defer server.Close()
	client := s3.NewFromConfig(aws.Config{Region: "eu-west-2", Credentials: aws.AnonymousCredentials{}}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(server.URL)
		o.UsePathStyle = true
	})
	err := pruneExpiredBackups(context.Background(), client, &models.GitHubStorageDestination{Bucket: "backups", Prefix: "vaultpulse", RetentionDays: 30}, "team", "team/repo")
	if err == nil || !strings.Contains(err.Error(), "AccessDenied") || !deleted {
		t.Fatalf("partial S3 deletion failure was ignored: %v", err)
	}
}
