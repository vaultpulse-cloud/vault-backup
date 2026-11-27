package githubbackup

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	transfertypes "github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type archiveStorage interface {
	Upload(context.Context, string, *os.File, int64, map[string]string) error
	Download(context.Context, string) (io.ReadCloser, error)
	Prune(context.Context, string, string) error
	Validate(context.Context) error
}

// Serialize enqueuing with location changes so a pending job always prevents
// switching the storage provider or archive namespace out from under it.
func lockConfiguredDestination(tx *gorm.DB, orgID, installationID string) error {
	if err := lockStorageInstallation(tx, orgID, installationID); err != nil {
		return err
	}
	var view DestinationView
	if err := tx.Model(&models.GitHubStorageDestination{}).Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("provider, bucket, region, role_arn, auth_type, azure_account, azure_container, azure_tenant_id, azure_client_id, (COALESCE(access_key_id, '') <> '' AND COALESCE(secret_access_key, '') <> '') AS has_access_keys, (COALESCE(azure_client_secret, '') <> '') AS has_azure_client_secret").
		Where("org_id = ? AND installation_id = ?", orgID, installationID).Take(&view).Error; err != nil {
		return err
	}
	if !view.isConfigured() {
		return ErrDestinationNotConfigured
	}
	return nil
}

func lockStorageInstallation(tx *gorm.DB, orgID, installationID string) error {
	var installation models.GitHubInstallation
	return tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND org_id = ?", installationID, orgID).Take(&installation).Error
}

func storageProvider(destination *models.GitHubStorageDestination) string {
	if destination.Provider == "" {
		return "s3"
	}
	return destination.Provider
}

func newArchiveStorage(ctx context.Context, destination *models.GitHubStorageDestination) (archiveStorage, error) {
	switch storageProvider(destination) {
	case "s3":
		client, err := newS3Client(ctx, destination)
		if err != nil {
			return nil, err
		}
		return &s3ArchiveStorage{client: client, destination: destination}, nil
	case "azure":
		return newAzureStorage(destination)
	default:
		return nil, fmt.Errorf("unsupported archive storage provider")
	}
}

func archivePrefix(destination *models.GitHubStorageDestination, accountLogin, fullName string) string {
	return path.Join(destination.Prefix, "github", accountLogin, strings.ReplaceAll(fullName, "/", "--")) + "/"
}

func retentionCutoff(destination *models.GitHubStorageDestination) time.Time {
	return time.Now().UTC().Add(-time.Duration(destination.RetentionDays) * 24 * time.Hour)
}

type s3ArchiveStorage struct {
	client      *s3.Client
	destination *models.GitHubStorageDestination
}

func (s *s3ArchiveStorage) Upload(ctx context.Context, key string, file *os.File, size int64, metadata map[string]string) error {
	_, err := transfermanager.New(s.client).UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket: aws.String(s.destination.Bucket), Key: aws.String(key), Body: file,
		ContentLength: aws.Int64(size), ContentType: aws.String("application/gzip"),
		ServerSideEncryption: transfertypes.ServerSideEncryptionAes256, Metadata: metadata,
	})
	return err
}

func (s *s3ArchiveStorage) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	object, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.destination.Bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	return object.Body, nil
}

func (s *s3ArchiveStorage) Prune(ctx context.Context, accountLogin, fullName string) error {
	return pruneExpiredBackups(ctx, s.client, s.destination, accountLogin, fullName)
}

func (s *s3ArchiveStorage) Validate(ctx context.Context) error {
	return validateS3Destination(ctx, s.client, s.destination)
}
