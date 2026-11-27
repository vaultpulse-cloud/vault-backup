package githubbackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
)

var azureAccountPattern = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
var azureContainerPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

type azureArchiveStorage struct {
	client      *azblob.Client
	destination *models.GitHubStorageDestination
}

func newAzureStorage(destination *models.GitHubStorageDestination) (*azureArchiveStorage, error) {
	if !DestinationResponse(destination).Configured || !validAzureLocation(destination.AzureAccount, destination.AzureContainer) {
		return nil, fmt.Errorf("Azure Blob destination is not configured")
	}
	credential, err := azidentity.NewClientSecretCredential(destination.AzureTenantID, destination.AzureClientID, destination.AzureClientSecret.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("configure Azure service principal: %w", err)
	}
	// Account names, not arbitrary endpoint URLs, keep customer input away
	// from internal services and limit this release to Azure public cloud.
	client, err := azblob.NewClient("https://"+destination.AzureAccount+".blob.core.windows.net/", credential, nil)
	if err != nil {
		return nil, fmt.Errorf("configure Azure Blob client: %w", err)
	}
	return &azureArchiveStorage{client: client, destination: destination}, nil
}

func validAzureLocation(account, containerName string) bool {
	return azureAccountPattern.MatchString(account) && azureContainerPattern.MatchString(containerName) && !strings.Contains(containerName, "--")
}

func (s *azureArchiveStorage) Upload(ctx context.Context, key string, file *os.File, _ int64, metadata map[string]string) error {
	azureMetadata := make(map[string]*string, len(metadata))
	for key, value := range metadata {
		azureMetadata[strings.ReplaceAll(key, "-", "_")] = &value
	}
	contentType := "application/gzip"
	_, err := s.client.UploadFile(ctx, s.destination.AzureContainer, key, file, &azblob.UploadFileOptions{
		Metadata: azureMetadata, HTTPHeaders: &blob.HTTPHeaders{BlobContentType: &contentType},
	})
	return err
}

func (s *azureArchiveStorage) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	result, err := s.client.DownloadStream(ctx, s.destination.AzureContainer, key, nil)
	if err != nil {
		return nil, err
	}
	return result.NewRetryReader(ctx, nil), nil
}

func (s *azureArchiveStorage) Prune(ctx context.Context, accountLogin, fullName string) error {
	prefix := archivePrefix(s.destination, accountLogin, fullName)
	cutoff := retentionCutoff(s.destination)
	pager := s.client.NewListBlobsFlatPager(s.destination.AzureContainer, &azblob.ListBlobsFlatOptions{
		Prefix: &prefix, Include: container.ListBlobsInclude{Versions: true, Snapshots: true},
	})
	var baseBlobs []string
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list expired Azure backups: %w", err)
		}
		for _, item := range page.Segment.BlobItems {
			if item == nil || item.Name == nil || item.Properties == nil || item.Properties.LastModified == nil {
				continue
			}
			modified := *item.Properties.LastModified
			if item.Snapshot != nil && *item.Snapshot != "" {
				// Snapshot contents can inherit an old Last-Modified value.
				// Retain snapshots based on when the snapshot was created.
				created, err := time.Parse(time.RFC3339Nano, *item.Snapshot)
				if err != nil {
					return fmt.Errorf("invalid Azure snapshot timestamp: %w", err)
				}
				modified = created
			}
			if !modified.Before(cutoff) {
				continue
			}
			client := s.client.ServiceClient().NewContainerClient(s.destination.AzureContainer).NewBlobClient(*item.Name)
			switch {
			case item.Snapshot != nil && *item.Snapshot != "":
				client, err = client.WithSnapshot(*item.Snapshot)
			case item.VersionID != nil && *item.VersionID != "":
				client, err = client.WithVersionID(*item.VersionID)
			default:
				baseBlobs = append(baseBlobs, *item.Name)
				continue
			}
			if err != nil {
				return fmt.Errorf("select Azure backup version: %w", err)
			}
			// Do not delete all snapshots along with a base blob: a newer
			// snapshot may still be inside the retention window.
			if _, err := client.Delete(ctx, nil); err != nil {
				return fmt.Errorf("delete expired Azure backup (check delete permission, snapshots and immutability policies): %w", err)
			}
		}
	}
	// Old snapshots must be removed before their base blob. Do not include
	// all snapshots in a delete: Azure must reject a base with newer ones.
	for _, name := range baseBlobs {
		if _, err := s.client.DeleteBlob(ctx, s.destination.AzureContainer, name, nil); err != nil {
			return fmt.Errorf("delete expired Azure base blob (retained snapshots or immutability may prevent deletion): %w", err)
		}
	}
	return nil
}

func (s *azureArchiveStorage) Validate(ctx context.Context) error {
	key := path.Join(s.destination.Prefix, "github", ".vaultpulse-connection-test-"+uuid.NewString())
	payload := []byte("Vault Backup Azure Blob destination check")
	uploaded, err := s.client.UploadBuffer(ctx, s.destination.AzureContainer, key, payload, nil)
	if err != nil {
		return fmt.Errorf("Azure write test failed (check service principal, container RBAC and network access): %w", err)
	}
	pager := s.client.NewListBlobsFlatPager(s.destination.AzureContainer, &azblob.ListBlobsFlatOptions{
		Prefix: &key, Include: container.ListBlobsInclude{Versions: true, Snapshots: true},
	})
	_, listErr := pager.NextPage(ctx)
	reader, readErr := s.Download(ctx, key)
	if readErr == nil {
		data, err := io.ReadAll(io.LimitReader(reader, int64(len(payload)+1)))
		readErr = errors.Join(err, reader.Close())
		if readErr == nil && string(data) != string(payload) {
			readErr = fmt.Errorf("probe content did not match")
		}
	}
	client := s.client.ServiceClient().NewContainerClient(s.destination.AzureContainer).NewBlobClient(key)
	if uploaded.VersionID != nil && *uploaded.VersionID != "" {
		client, err = client.WithVersionID(*uploaded.VersionID)
	}
	var deleteErr error
	if err != nil {
		deleteErr = err
	} else {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, deleteErr = client.Delete(cleanupCtx, nil)
	}
	var failures []error
	if readErr != nil {
		failures = append(failures, fmt.Errorf("Azure read permission/content test failed: %w", readErr))
	}
	if listErr != nil {
		failures = append(failures, fmt.Errorf("Azure version-list permission test failed: %w", listErr))
	}
	if deleteErr != nil {
		failures = append(failures, fmt.Errorf("Azure probe exact-version cleanup failed: %w", deleteErr))
	}
	return errors.Join(failures...)
}
