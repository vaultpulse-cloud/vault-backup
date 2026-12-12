package githubbackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/githubapp"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/secure"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Service struct {
	db            *gorm.DB
	appID         string
	appPrivateKey string
}

var (
	ErrDestinationNotConfigured = errors.New("customer backup storage destination is not configured")
	ErrBackupAlreadyActive      = errors.New("a backup run is already pending or running for this repository")
	ErrRestoreAlreadyActive     = errors.New("a restore is already pending or running for this repository")
	// ErrRestoreTargetNotEmpty is an early check against the cached inventory;
	// the worker re-checks the live repository before pushing anything.
	ErrRestoreTargetNotEmpty = errors.New("restore target already has content; create a new empty repository on GitHub, refresh repositories, and choose it")
	awsRegionPattern         = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)*-[0-9]+$`)
	roleARNPattern           = regexp.MustCompile(`^arn:(aws|aws-us-gov|aws-cn):iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$`)
	lfsFilterPattern         = regexp.MustCompile(`(?m)^[^#\n]*\bfilter=lfs\b`)
	ipBucketPattern          = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)
	accessKeyPattern         = regexp.MustCompile(`^AKIA[A-Z0-9]{16}$`)
	secretKeyPattern         = regexp.MustCompile(`^[A-Za-z0-9/+=]{40}$`)
)

func New(db *gorm.DB, appID, appPrivateKey string) *Service {
	return &Service{db: db, appID: appID, appPrivateKey: appPrivateKey}
}

type DestinationInput struct {
	Provider          string `json:"provider"`
	AzureAccount      string `json:"azure_account"`
	AzureContainer    string `json:"azure_container"`
	AzureTenantID     string `json:"azure_tenant_id"`
	AzureClientID     string `json:"azure_client_id"`
	AzureClientSecret string `json:"azure_client_secret"`
	Bucket            string `json:"bucket"`
	Region            string `json:"region"`
	RoleARN           string `json:"role_arn"`
	Prefix            string `json:"prefix"`
	AuthType          string `json:"auth_type"`
	AccessKeyID       string `json:"access_key_id"`
	SecretAccessKey   string `json:"secret_access_key"`
}

type DestinationView struct {
	Provider             string `json:"provider"`
	AzureAccount         string `json:"azure_account"`
	AzureContainer       string `json:"azure_container"`
	AzureTenantID        string `json:"azure_tenant_id"`
	AzureClientID        string `json:"azure_client_id"`
	HasAzureClientSecret bool   `json:"has_azure_client_secret"`
	ID                   string `json:"id"`
	InstallationID       string `json:"installation_id"`
	Bucket               string `json:"bucket"`
	Region               string `json:"region"`
	RoleARN              string `json:"role_arn"`
	Prefix               string `json:"prefix"`
	ExternalID           string `json:"external_id"`
	RetentionDays        int    `json:"retention_days"`
	Configured           bool   `json:"configured"`
	AuthType             string `json:"auth_type"`
	HasAccessKeys        bool   `json:"has_access_keys"`
	// TrustedPrincipalARN is the Vault Backup identity the customer role must trust.
	TrustedPrincipalARN string `json:"trusted_principal_arn,omitempty"`
}

func (s *Service) GetOrCreateDestination(orgID, installationID string) (*models.GitHubStorageDestination, error) {
	var installation models.GitHubInstallation
	if err := s.db.Where("id = ? AND org_id = ?", installationID, orgID).First(&installation).Error; err != nil {
		return nil, err
	}
	// The lookup target must start empty: GORM adds a non-zero primary key on
	// the destination struct to the WHERE clause, which would miss existing rows.
	var destination models.GitHubStorageDestination
	if err := s.db.Where("installation_id = ?", installation.ID).
		Attrs(models.GitHubStorageDestination{
			ID:             uuid.NewString(),
			OrgID:          orgID,
			InstallationID: installation.ID,
			RetentionDays:  30,
			Prefix:         "vaultpulse",
			ExternalID:     secure.EncryptedString(""),
		}).
		FirstOrCreate(&destination).Error; err != nil {
		return nil, err
	}
	if destination.ExternalID == "" {
		destination.ExternalID = secure.EncryptedString("vp-" + uuid.NewString())
		if err := s.db.Model(&destination).Update("external_id", destination.ExternalID).Error; err != nil {
			return nil, err
		}
	}
	return &destination, nil
}

func (s *Service) SaveDestination(ctx context.Context, destination *models.GitHubStorageDestination, input DestinationInput) error {
	var saved models.GitHubStorageDestination
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Match connection removal's installation-first lock order.
		if err := lockStorageInstallation(tx, destination.OrgID, destination.InstallationID); err != nil {
			return err
		}
		var current models.GitHubStorageDestination
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND org_id = ? AND installation_id = ?", destination.ID, destination.OrgID, destination.InstallationID).
			First(&current).Error; err != nil {
			return err
		}
		candidate, err := destinationCandidate(&current, input)
		if err != nil {
			return err
		}
		if !sameArchiveLocation(&current, &candidate) {
			var history int64
			if err := tx.Model(&models.GitHubBackupRun{}).
				Joins("JOIN git_hub_repositories r ON r.id = git_hub_backup_runs.repository_id").
				Where("r.installation_id = ? AND (git_hub_backup_runs.status IN ? OR git_hub_backup_runs.s3_key <> '')",
					current.InstallationID, []string{"pending", "running"}).Count(&history).Error; err != nil {
				return err
			}
			if history > 0 {
				return fmt.Errorf("storage location cannot change while backup history or active jobs exist; changing providers does not migrate archives. Use a separate GitHub connection without backup history")
			}
		}
		if err := validateDestination(ctx, &candidate); err != nil {
			return fmt.Errorf("could not validate backup storage destination: %w", err)
		}
		checkedAt, passed := time.Now().UTC(), true
		candidate.LastTestAt, candidate.LastTestPassed = &checkedAt, &passed
		if err := tx.Model(&current).Updates(map[string]any{
			"provider": candidate.Provider, "azure_account": candidate.AzureAccount,
			"azure_container": candidate.AzureContainer, "azure_tenant_id": candidate.AzureTenantID,
			"azure_client_id": candidate.AzureClientID, "azure_client_secret": candidate.AzureClientSecret,
			"bucket": candidate.Bucket, "region": candidate.Region, "role_arn": candidate.RoleARN,
			"prefix": candidate.Prefix, "auth_type": candidate.AuthType,
			"access_key_id": candidate.AccessKeyID, "secret_access_key": candidate.SecretAccessKey,
			"last_test_at": candidate.LastTestAt, "last_test_passed": candidate.LastTestPassed,
		}).Error; err != nil {
			return err
		}
		candidate.UpdatedAt = current.UpdatedAt
		saved = candidate
		return nil
	})
	if err == nil {
		*destination = saved
	}
	return err
}

func sameArchiveLocation(a, b *models.GitHubStorageDestination) bool {
	if storageProvider(a) != storageProvider(b) || a.Prefix != b.Prefix {
		return false
	}
	if storageProvider(a) == "azure" {
		return a.AzureAccount == b.AzureAccount && a.AzureContainer == b.AzureContainer
	}
	return a.Bucket == b.Bucket && a.Region == b.Region
}

func destinationCandidate(destination *models.GitHubStorageDestination, input DestinationInput) (models.GitHubStorageDestination, error) {
	candidate := *destination
	input.Provider = strings.TrimSpace(input.Provider)
	if input.Provider == "" {
		input.Provider = storageProvider(destination)
	}
	candidate.Provider = input.Provider
	input.Prefix = strings.Trim(strings.TrimSpace(input.Prefix), "/")
	if strings.Contains(input.Prefix, "..") || strings.ContainsAny(input.Prefix, "\\\x00") || len(input.Prefix) > 400 {
		return candidate, fmt.Errorf("object prefix must be a relative path without '..' and no longer than 400 characters")
	}
	candidate.Prefix = input.Prefix
	if input.Provider == "azure" {
		input.AzureAccount = strings.TrimSpace(input.AzureAccount)
		input.AzureContainer = strings.TrimSpace(input.AzureContainer)
		input.AzureTenantID = strings.TrimSpace(input.AzureTenantID)
		input.AzureClientID = strings.TrimSpace(input.AzureClientID)
		if !validAzureLocation(input.AzureAccount, input.AzureContainer) {
			return candidate, fmt.Errorf("enter a valid Azure public-cloud storage account name and container name")
		}
		if !validAzureIdentity(input.AzureTenantID) || !validAzureIdentity(input.AzureClientID) {
			return candidate, fmt.Errorf("Azure tenant ID and application client ID must be UUIDs")
		}
		if input.AuthType != "" && input.AuthType != "client_secret" {
			return candidate, fmt.Errorf("Azure authentication type must be client_secret")
		}
		if input.Bucket != "" || input.Region != "" || input.RoleARN != "" || input.AccessKeyID != "" || input.SecretAccessKey != "" {
			return candidate, fmt.Errorf("do not provide AWS fields for Azure Blob storage")
		}
		candidate.AzureAccount, candidate.AzureContainer = input.AzureAccount, input.AzureContainer
		candidate.AzureTenantID, candidate.AzureClientID = input.AzureTenantID, input.AzureClientID
		if input.AzureClientSecret != "" {
			if strings.TrimSpace(input.AzureClientSecret) == "" || len(input.AzureClientSecret) > 4096 || strings.ContainsAny(input.AzureClientSecret, "\x00\r\n") {
				return candidate, fmt.Errorf("enter a valid Azure client secret value")
			}
			candidate.AzureClientSecret = secure.EncryptedString(input.AzureClientSecret)
		} else if storageProvider(destination) != "azure" || destination.AzureClientSecret == "" ||
			destination.AzureAccount != candidate.AzureAccount || destination.AzureContainer != candidate.AzureContainer ||
			destination.AzureTenantID != candidate.AzureTenantID || destination.AzureClientID != candidate.AzureClientID {
			return candidate, fmt.Errorf("Azure client secret value is required for a new connection or changed account, container or identity")
		}
		candidate.AuthType = "client_secret"
		candidate.Bucket, candidate.Region, candidate.RoleARN = "", "", ""
		candidate.AccessKeyID, candidate.SecretAccessKey = "", ""
		return candidate, nil
	}
	if input.Provider != "s3" {
		return candidate, fmt.Errorf("storage provider must be s3 or azure")
	}
	if input.AzureAccount != "" || input.AzureContainer != "" || input.AzureTenantID != "" || input.AzureClientID != "" || input.AzureClientSecret != "" {
		return candidate, fmt.Errorf("do not provide Azure fields for S3 storage")
	}
	input.Bucket = strings.TrimSpace(input.Bucket)
	input.Region = strings.TrimSpace(input.Region)
	input.RoleARN = strings.TrimSpace(input.RoleARN)
	input.AuthType = strings.TrimSpace(input.AuthType)
	if input.AuthType == "" {
		input.AuthType = "role"
	}
	if !validBucketName(input.Bucket) {
		return candidate, fmt.Errorf("enter a valid S3 bucket name")
	}
	if !awsRegionPattern.MatchString(input.Region) {
		return candidate, fmt.Errorf("enter a valid AWS region")
	}
	candidate.Bucket = input.Bucket
	candidate.Region = input.Region
	candidate.RoleARN = input.RoleARN
	candidate.Prefix = input.Prefix
	switch input.AuthType {
	case "role":
		if input.AccessKeyID != "" || input.SecretAccessKey != "" {
			return candidate, fmt.Errorf("do not provide access keys for an IAM role connection")
		}
		if !roleARNPattern.MatchString(input.RoleARN) || strings.HasSuffix(input.RoleARN, "/") {
			return candidate, fmt.Errorf("enter a valid IAM role ARN")
		}
		candidate.AccessKeyID, candidate.SecretAccessKey = "", ""
	case "access_keys":
		if input.RoleARN != "" {
			return candidate, fmt.Errorf("do not provide a role ARN for an access-key connection")
		}
		if (input.AccessKeyID == "") != (input.SecretAccessKey == "") {
			return candidate, fmt.Errorf("provide both access key ID and secret access key to replace credentials")
		}
		if input.AccessKeyID != "" {
			if !accessKeyPattern.MatchString(input.AccessKeyID) || !secretKeyPattern.MatchString(input.SecretAccessKey) {
				return candidate, fmt.Errorf("enter a valid long-lived IAM access key ID and secret access key; temporary session credentials are not supported")
			}
			candidate.AccessKeyID, candidate.SecretAccessKey = secure.EncryptedString(input.AccessKeyID), secure.EncryptedString(input.SecretAccessKey)
		} else if destination.AuthType != "access_keys" || destination.AccessKeyID == "" || destination.SecretAccessKey == "" {
			return candidate, fmt.Errorf("access key ID and secret access key are required for a new access-key connection")
		}
		candidate.RoleARN = ""
	default:
		return candidate, fmt.Errorf("authentication type must be role or access_keys")
	}
	candidate.AuthType = input.AuthType
	candidate.AzureAccount, candidate.AzureContainer, candidate.AzureTenantID, candidate.AzureClientID, candidate.AzureClientSecret = "", "", "", "", ""
	return candidate, nil
}

func validAzureIdentity(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && len(value) == 36
}

func DestinationResponse(destination *models.GitHubStorageDestination) DestinationView {
	authType := destination.AuthType
	if authType == "" {
		authType = "role"
	}
	hasKeys := destination.AccessKeyID != "" && destination.SecretAccessKey != ""
	provider := storageProvider(destination)
	view := DestinationView{
		Provider: provider, AzureAccount: destination.AzureAccount, AzureContainer: destination.AzureContainer,
		AzureTenantID: destination.AzureTenantID, AzureClientID: destination.AzureClientID,
		HasAzureClientSecret: destination.AzureClientSecret != "",
		ID:                   destination.ID,
		InstallationID:       destination.InstallationID,
		Bucket:               destination.Bucket,
		Region:               destination.Region,
		RoleARN:              destination.RoleARN,
		Prefix:               destination.Prefix,
		ExternalID:           destination.ExternalID.String(),
		RetentionDays:        destination.RetentionDays,
		AuthType:             authType,
		HasAccessKeys:        hasKeys,
	}
	view.Configured = view.isConfigured()
	return view
}

func (view DestinationView) isConfigured() bool {
	switch view.Provider {
	case "", "s3":
		authConfigured := ((view.AuthType == "" || view.AuthType == "role") && view.RoleARN != "") ||
			(view.AuthType == "access_keys" && view.HasAccessKeys)
		return view.Bucket != "" && view.Region != "" && authConfigured
	case "azure":
		return view.AuthType == "client_secret" && validAzureLocation(view.AzureAccount, view.AzureContainer) &&
			validAzureIdentity(view.AzureTenantID) && validAzureIdentity(view.AzureClientID) && view.HasAzureClientSecret
	default:
		return false
	}
}

func (s *Service) EnqueueBackup(orgID, installationID, repositoryID string) (*models.GitHubBackupRun, error) {
	var repository models.GitHubRepository
	if err := s.db.Joins("JOIN git_hub_installations ON git_hub_installations.id = git_hub_repositories.installation_id").
		Where("git_hub_repositories.id = ? AND git_hub_repositories.installation_id = ? AND git_hub_installations.org_id = ? AND git_hub_repositories.available = ? AND git_hub_repositories.backup_enabled = ?",
			repositoryID, installationID, orgID, true, true).
		First(&repository).Error; err != nil {
		return nil, err
	}
	if err := RequireRepositoryEntitled(s.db, orgID, repositoryID); err != nil {
		return nil, err
	}
	var destination models.GitHubStorageDestination
	if err := s.db.Where("org_id = ? AND installation_id = ?", orgID, installationID).
		First(&destination).Error; err != nil {
		return nil, fmt.Errorf("load customer backup storage destination: %w", err)
	}
	if !DestinationResponse(&destination).Configured {
		return nil, ErrDestinationNotConfigured
	}

	now := time.Now().UTC()
	run := models.GitHubBackupRun{}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := lockConfiguredDestination(tx, orgID, installationID); err != nil {
			return err
		}
		var current models.GitHubRepository
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND backup_enabled = ? AND available = ?", repository.ID, true, true).
			First(&current).Error; err != nil {
			return err
		}
		var activeRuns int64
		if err := tx.Model(&models.GitHubBackupRun{}).
			Where("repository_id = ? AND status IN ?", current.ID, []string{"pending", "running"}).
			Count(&activeRuns).Error; err != nil {
			return err
		}
		if activeRuns > 0 {
			return ErrBackupAlreadyActive
		}
		run = models.GitHubBackupRun{
			ID:           uuid.NewString(),
			RepositoryID: current.ID,
			ScheduledFor: now,
			Status:       "pending",
		}
		return tx.Create(&run).Error
	}); err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *Service) ListRuns(orgID, installationID string, limit int) ([]models.GitHubBackupRun, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	runs := []models.GitHubBackupRun{}
	err := s.db.Table("git_hub_backup_runs").
		Select("git_hub_backup_runs.*").
		Joins("JOIN git_hub_repositories ON git_hub_repositories.id = git_hub_backup_runs.repository_id").
		Joins("JOIN git_hub_installations ON git_hub_installations.id = git_hub_repositories.installation_id").
		Where("git_hub_installations.org_id = ? AND git_hub_installations.id = ?", orgID, installationID).
		Order("git_hub_backup_runs.created_at DESC").
		Limit(limit).Scan(&runs).Error
	return runs, err
}

func (s *Service) EnqueueRestore(orgID, installationID, backupRunID, targetRepositoryID string) (*models.GitHubRestoreRun, error) {
	var backupRun models.GitHubBackupRun
	if err := s.db.Table("git_hub_backup_runs").
		Select("git_hub_backup_runs.*").
		Joins("JOIN git_hub_repositories ON git_hub_repositories.id = git_hub_backup_runs.repository_id").
		Joins("JOIN git_hub_installations ON git_hub_installations.id = git_hub_repositories.installation_id").
		Where("git_hub_backup_runs.id = ? AND git_hub_backup_runs.status = ? AND git_hub_backup_runs.s3_key <> '' AND git_hub_installations.org_id = ? AND git_hub_installations.id = ?",
			backupRunID, "completed", orgID, installationID).
		First(&backupRun).Error; err != nil {
		return nil, err
	}
	var source models.GitHubRepository
	if err := s.db.First(&source, "id = ?", backupRun.RepositoryID).Error; err != nil {
		return nil, err
	}
	var target models.GitHubRepository
	if err := s.db.Where("id = ? AND available = ?", targetRepositoryID, true).
		First(&target).Error; err != nil {
		return nil, err
	}
	if _, _, err := s.restoreInstallations(orgID, source.InstallationID, target.InstallationID); err != nil {
		return nil, err
	}
	if source.ID == target.ID {
		return nil, fmt.Errorf("restore target must be a different repository")
	}
	if target.SizeKB > 0 {
		return nil, ErrRestoreTargetNotEmpty
	}
	if source.Private && !target.Private {
		return nil, fmt.Errorf("restore target must be private because the source repository is private")
	}
	var destination models.GitHubStorageDestination
	if err := s.db.Where("org_id = ? AND installation_id = ?", orgID, installationID).
		First(&destination).Error; err != nil {
		return nil, fmt.Errorf("load customer backup storage destination: %w", err)
	}
	if !DestinationResponse(&destination).Configured {
		return nil, ErrDestinationNotConfigured
	}

	restore := models.GitHubRestoreRun{}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := lockConfiguredDestination(tx, orgID, installationID); err != nil {
			return err
		}
		var current models.GitHubRepository
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND installation_id = ? AND available = ?", target.ID, target.InstallationID, true).
			First(&current).Error; err != nil {
			return err
		}
		var activeRuns int64
		if err := tx.Model(&models.GitHubRestoreRun{}).
			Where("target_repository_id = ? AND status IN ?", current.ID, []string{"pending", "running"}).
			Count(&activeRuns).Error; err != nil {
			return err
		}
		if activeRuns > 0 {
			return ErrRestoreAlreadyActive
		}
		restore = models.GitHubRestoreRun{
			ID:                 uuid.NewString(),
			BackupRunID:        backupRun.ID,
			TargetRepositoryID: current.ID,
			Status:             "pending",
		}
		return tx.Create(&restore).Error
	})
	if err != nil {
		return nil, err
	}
	return &restore, nil
}

// ErrRepositoryNotAccessible means GitHub created the repository but the App
// installation is limited to selected repositories and was not granted it.
var ErrRepositoryNotAccessible = errors.New("the repository was created on GitHub, but the Vault Backup App cannot access it; add it to the App's repository access on GitHub, refresh repositories, then restore into it as an existing repository")

func (s *Service) restoreInstallations(orgID, sourceID, targetID string) (*models.GitHubInstallation, *models.GitHubInstallation, error) {
	var source, target models.GitHubInstallation
	if err := s.db.First(&source, "id = ? AND org_id = ?", sourceID, orgID).Error; err != nil {
		return nil, nil, err
	}
	if err := s.db.First(&target, "id = ? AND org_id = ?", targetID, orgID).Error; err != nil {
		return nil, nil, err
	}
	for _, installation := range []*models.GitHubInstallation{&source, &target} {
		if installation.Status != "active" {
			return nil, nil, fmt.Errorf("source and destination GitHub App installations must be active")
		}
		if err := RequireEntitled(s.db, installation); err != nil {
			return nil, nil, err
		}
	}
	return &source, &target, nil
}

// A restore target may be created in another entitled installation of the same
// workspace. Only the source installation needs configured backup storage.
func (s *Service) CreateRestoreTarget(ctx context.Context, orgID, installationID, backupRunID, name string, private bool, targetID string) (*models.GitHubRepository, error) {
	if targetID == "" {
		targetID = installationID
	}
	sourceInstallation, installation, err := s.restoreInstallations(orgID, installationID, targetID)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if len(name) > 100 || !validRepositoryName(installation.AccountLogin+"/"+name) || strings.HasSuffix(strings.ToLower(name), ".git") {
		return nil, fmt.Errorf("repository name may only contain letters, numbers, '-', '_' and '.', up to 100 characters")
	}
	var backupRun models.GitHubBackupRun
	if err := s.db.Table("git_hub_backup_runs").
		Select("git_hub_backup_runs.*").
		Joins("JOIN git_hub_repositories ON git_hub_repositories.id = git_hub_backup_runs.repository_id").
		Where("git_hub_backup_runs.id = ? AND git_hub_backup_runs.status = ? AND git_hub_backup_runs.s3_key <> '' AND git_hub_repositories.installation_id = ?",
			backupRunID, "completed", sourceInstallation.ID).
		First(&backupRun).Error; err != nil {
		return nil, err
	}
	var source models.GitHubRepository
	if err := s.db.First(&source, "id = ?", backupRun.RepositoryID).Error; err != nil {
		return nil, err
	}
	var destination models.GitHubStorageDestination
	if err := s.db.Where("org_id = ? AND installation_id = ?", orgID, sourceInstallation.ID).First(&destination).Error; err != nil {
		return nil, fmt.Errorf("load source backup storage destination: %w", err)
	}
	if !DestinationResponse(&destination).Configured {
		return nil, ErrDestinationNotConfigured
	}

	client, err := githubapp.NewClient(s.appID, s.appPrivateKey)
	if err != nil {
		return nil, err
	}
	created, err := client.CreateRepository(ctx, installation.InstallationID, installation.AccountLogin, installation.AccountType,
		name, private || source.Private, "Restored by Vault Backup from a backup of "+source.FullName)
	if err != nil {
		return nil, err
	}
	if _, _, err := client.CreateRepositoryWriteToken(ctx, installation.InstallationID, created.ID); err != nil {
		return nil, fmt.Errorf("%w (%s)", ErrRepositoryNotAccessible, created.FullName)
	}
	return upsertRepository(s.db, installation.ID, *created)
}

func upsertRepository(db *gorm.DB, installationID string, repository githubapp.Repository) (*models.GitHubRepository, error) {
	record := models.GitHubRepository{
		ID:             uuid.NewString(),
		InstallationID: installationID,
		GitHubRepoID:   repository.ID,
		FullName:       repository.FullName,
		Private:        repository.Private,
		DefaultBranch:  repository.DefaultBranch,
		SizeKB:         repository.Size,
		Archived:       repository.Archived,
		Available:      true,
	}
	if err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "installation_id"}, {Name: "git_hub_repo_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"full_name", "private", "default_branch", "size_kb", "archived", "available", "updated_at"}),
	}).Create(&record).Error; err != nil {
		return nil, err
	}
	var stored models.GitHubRepository
	if err := db.Where("installation_id = ? AND git_hub_repo_id = ?", installationID, repository.ID).First(&stored).Error; err != nil {
		return nil, err
	}
	return &stored, nil
}

type RestoreRunView struct {
	models.GitHubRestoreRun
	TargetFullName       string `json:"target_full_name"`
	SourceInstallationID string `json:"source_installation_id"`
	TargetInstallationID string `json:"target_installation_id"`
}

func (s *Service) ListRestores(orgID, installationID string, limit int) ([]RestoreRunView, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	restores := []RestoreRunView{}
	err := s.db.Table("git_hub_restore_runs").
		Select("git_hub_restore_runs.*, COALESCE(target.full_name, git_hub_restore_runs.bulk_target_full_name) AS target_full_name, source.installation_id AS source_installation_id, COALESCE(target.installation_id, git_hub_restore_runs.bulk_target_installation_id) AS target_installation_id").
		Joins("LEFT JOIN git_hub_repositories target ON target.id = git_hub_restore_runs.target_repository_id").
		Joins("JOIN git_hub_installations target_installation ON target_installation.id = COALESCE(target.installation_id, git_hub_restore_runs.bulk_target_installation_id)").
		Joins("JOIN git_hub_backup_runs backup ON backup.id = git_hub_restore_runs.backup_run_id").
		Joins("JOIN git_hub_repositories source ON source.id = backup.repository_id").
		Joins("JOIN git_hub_installations source_installation ON source_installation.id = source.installation_id").
		Where("source_installation.org_id = ? AND target_installation.org_id = ? AND (source.installation_id = ? OR target_installation.id = ?)", orgID, orgID, installationID, installationID).
		Order("git_hub_restore_runs.created_at DESC").
		Limit(limit).Scan(&restores).Error
	return restores, err
}

func (s *Service) ValidateInstallation(ctx context.Context, orgID, installationID string) (string, error) {
	var destination models.GitHubStorageDestination
	if err := s.db.Where("org_id = ? AND installation_id = ?", orgID, installationID).
		First(&destination).Error; err != nil {
		return "", err
	}
	if !DestinationResponse(&destination).Configured {
		return "", fmt.Errorf("configure a backup storage destination first")
	}
	testErr := validateDestination(ctx, &destination)
	result := s.db.Model(&models.GitHubStorageDestination{}).
		Where("id = ? AND updated_at = ?", destination.ID, destination.UpdatedAt).
		Updates(map[string]any{"last_test_at": time.Now().UTC(), "last_test_passed": testErr == nil})
	if result.Error != nil {
		return "", fmt.Errorf("record storage connection test: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return "", fmt.Errorf("storage configuration changed during testing; test the saved configuration again")
	}
	if testErr != nil {
		return "", testErr
	}
	return "Storage destination write, read, list and cleanup checks passed", nil
}

func (s *Service) StartWorker(ctx context.Context) {
	var workers sync.WaitGroup
	workers.Add(3)
	go func() {
		defer workers.Done()
		s.runScheduler(ctx)
	}()
	go func() {
		defer workers.Done()
		s.runBackupWorker(ctx)
	}()
	go func() {
		defer workers.Done()
		s.runRestoreWorker(ctx)
	}()
	<-ctx.Done()
	workers.Wait()
}

func (s *Service) runScheduler(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	s.enqueueScheduledBackups()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.enqueueScheduledBackups()
		}
	}
}

func (s *Service) runBackupWorker(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		s.processPending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) runRestoreWorker(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		s.processPendingRestores(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) enqueueScheduledBackups() {
	now := time.Now().UTC()
	entitledIDs, err := entitledRepositoryIDs(s.db)
	if err != nil {
		log.Printf("GitHub backup scheduler could not evaluate plan limits: %v", err)
		return
	}
	if len(entitledIDs) == 0 {
		return
	}
	var repositories []models.GitHubRepository
	err = s.db.Joins("JOIN git_hub_installations ON git_hub_installations.id = git_hub_repositories.installation_id").
		Joins("JOIN git_hub_storage_destinations ON git_hub_storage_destinations.installation_id = git_hub_installations.id").
		Where("git_hub_repositories.backup_enabled = ? AND git_hub_repositories.available = ? AND git_hub_installations.status = ? AND git_hub_repositories.id IN ? AND (git_hub_storage_destinations.bucket <> '' OR (git_hub_storage_destinations.provider = 'azure' AND git_hub_storage_destinations.azure_container <> '')) AND (git_hub_repositories.next_backup_at IS NULL OR git_hub_repositories.next_backup_at <= ?)",
			true, true, "active", entitledIDs, now).
		Limit(100).Find(&repositories).Error
	if err != nil {
		log.Printf("GitHub backup scheduler could not find due repositories: %v", err)
		return
	}
	for _, repository := range repositories {
		err := s.db.Transaction(func(tx *gorm.DB) error {
			var installation models.GitHubInstallation
			if err := tx.First(&installation, "id = ?", repository.InstallationID).Error; err != nil {
				return err
			}
			var organization models.Organization
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&organization, "id = ?", installation.OrgID).Error; err != nil {
				return err
			}
			if err := lockConfiguredDestination(tx, installation.OrgID, installation.ID); err != nil {
				return err
			}
			var current models.GitHubRepository
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND backup_enabled = ? AND available = ? AND (next_backup_at IS NULL OR next_backup_at <= ?)",
					repository.ID, true, true, now).
				First(&current).Error; err != nil {
				return err
			}
			scheduledFor := now
			interval, err := EffectiveBackupInterval(organization.BackupInterval, current.BackupInterval)
			if err != nil {
				return err
			}
			if current.NextBackupAt != nil {
				scheduledFor = *current.NextBackupAt
			}
			run := models.GitHubBackupRun{
				ID:           uuid.NewString(),
				RepositoryID: current.ID,
				ScheduledFor: scheduledFor,
				Status:       "pending",
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&run).Error; err != nil {
				return err
			}
			next := scheduledFor.Add(interval)
			if !next.After(now) {
				next = now.Add(interval)
			}
			return tx.Model(&current).Update("next_backup_at", next).Error
		})
		if err == gorm.ErrRecordNotFound {
			continue
		}
		if err != nil {
			log.Printf("GitHub backup scheduler could not enqueue repository %s: %v", repository.ID, err)
		}
	}
}

func (s *Service) processPending(ctx context.Context) {
	for i := 0; i < 2; i++ {
		if ctx.Err() != nil {
			return
		}
		var run models.GitHubBackupRun
		now := time.Now().UTC()
		err := s.db.Transaction(func(tx *gorm.DB) error {
			result := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
				Where("status = 'pending' OR (status = 'running' AND started_at < ?)", now.Add(-3*time.Hour)).
				Order("created_at ASC").First(&run)
			if result.Error != nil {
				return result.Error
			}
			return tx.Model(&run).Updates(map[string]any{
				"status":        "running",
				"started_at":    now,
				"error_message": "",
			}).Error
		})
		if err == gorm.ErrRecordNotFound {
			return
		}
		if err != nil {
			log.Printf("GitHub backup worker could not claim a job: %v", err)
			return
		}
		if err := s.runBackup(ctx, &run); err != nil {
			log.Printf("GitHub backup run %s failed: %v", run.ID, err)
			completed := time.Now().UTC()
			if updateErr := s.db.Model(&run).Updates(map[string]any{
				"status":        "failed",
				"completed_at":  completed,
				"error_message": safeError(err),
			}).Error; updateErr != nil {
				log.Printf("Could not mark GitHub backup run %s failed: %v", run.ID, updateErr)
			}
			continue
		}
	}
}

func (s *Service) processPendingRestores(ctx context.Context) {
	for i := 0; i < 1; i++ {
		if ctx.Err() != nil {
			return
		}
		var restore models.GitHubRestoreRun
		var interruptedCreation bool
		now := time.Now().UTC()
		err := s.db.Transaction(func(tx *gorm.DB) error {
			result := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
				Where("status = 'pending' OR (status = 'running' AND started_at < ?)", now.Add(-3*time.Hour)).
				Order("created_at ASC").First(&restore)
			if result.Error != nil {
				return result.Error
			}
			interruptedCreation = restore.Status == "running" && restore.BulkBatchID != "" && restore.TargetRepositoryID == ""
			return tx.Model(&restore).Updates(map[string]any{
				"status":        "running",
				"started_at":    now,
				"error_message": "",
			}).Error
		})
		if err == gorm.ErrRecordNotFound {
			return
		}
		if err != nil {
			log.Printf("GitHub restore worker could not claim a job: %v", err)
			return
		}
		var restoreErr error
		if interruptedCreation {
			restoreErr = fmt.Errorf("repository creation was interrupted; check %s on GitHub before retrying. The repository may already exist; refresh inventory and restore into it manually if empty", restore.BulkTargetFullName)
		} else if restoreErr = s.prepareBulkRestore(ctx, &restore); restoreErr == nil {
			restoreErr = s.runRestore(ctx, &restore)
		}
		if err := restoreErr; err != nil {
			log.Printf("GitHub restore run %s failed: %v", restore.ID, err)
			if updateErr := s.db.Model(&restore).Updates(map[string]any{
				"status":        "failed",
				"completed_at":  time.Now().UTC(),
				"error_message": safeError(err),
			}).Error; updateErr != nil {
				log.Printf("Could not mark GitHub restore run %s failed: %v", restore.ID, updateErr)
			}
			continue
		}
		if err := s.db.Model(&restore).Updates(map[string]any{
			"status":       "completed",
			"completed_at": time.Now().UTC(),
		}).Error; err != nil {
			log.Printf("Could not mark GitHub restore run %s completed: %v", restore.ID, err)
		}
	}
}

func (s *Service) runRestore(ctx context.Context, restore *models.GitHubRestoreRun) (resultErr error) {
	var backupRun models.GitHubBackupRun
	if err := s.db.First(&backupRun, "id = ? AND status = ?", restore.BackupRunID, "completed").Error; err != nil {
		return fmt.Errorf("load completed source backup: %w", err)
	}
	var source models.GitHubRepository
	if err := s.db.First(&source, "id = ?", backupRun.RepositoryID).Error; err != nil {
		return fmt.Errorf("load source repository: %w", err)
	}
	var target models.GitHubRepository
	if err := s.db.First(&target, "id = ? AND available = ?", restore.TargetRepositoryID, true).Error; err != nil {
		return fmt.Errorf("load target repository: %w", err)
	}
	if source.ID == target.ID {
		return fmt.Errorf("source and target must be different repositories")
	}
	if !validRepositoryName(target.FullName) {
		return fmt.Errorf("GitHub returned an invalid restore target name")
	}
	var installation models.GitHubInstallation
	if err := s.db.First(&installation, "id = ?", source.InstallationID).Error; err != nil {
		return fmt.Errorf("load GitHub installation: %w", err)
	}
	_, targetInstallation, err := s.restoreInstallations(installation.OrgID, installation.ID, target.InstallationID)
	if err != nil {
		return fmt.Errorf("check restore installation access: %w", err)
	}
	var destination models.GitHubStorageDestination
	if err := s.db.Where("org_id = ? AND installation_id = ?", installation.OrgID, installation.ID).
		First(&destination).Error; err != nil {
		return fmt.Errorf("load customer backup storage destination: %w", err)
	}
	defer func() {
		if resultErr != nil {
			resultErr = redactStorageError(resultErr, &destination)
		}
	}()
	if !DestinationResponse(&destination).Configured {
		return ErrDestinationNotConfigured
	}

	client, err := githubapp.NewClient(s.appID, s.appPrivateKey)
	if err != nil {
		return err
	}
	writeToken, _, err := client.CreateRepositoryWriteToken(ctx, targetInstallation.InstallationID, target.GitHubRepoID)
	if err != nil {
		return fmt.Errorf("create destination-scoped GitHub write token: %w", err)
	}
	targetDetails, err := client.GetRepository(ctx, writeToken, target.FullName)
	if err != nil {
		return err
	}
	if targetDetails.Size != 0 {
		return fmt.Errorf("restore target %s is not empty; restore only writes into a new, empty repository so existing history is never overwritten", target.FullName)
	}
	if source.Private && !targetDetails.Private {
		return fmt.Errorf("restore target must be private because the source repository is private")
	}

	workDir, err := os.MkdirTemp("", "vaultpulse-github-restore-*")
	if err != nil {
		return fmt.Errorf("create temporary restore directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	storage, err := newArchiveStorage(ctx, &destination)
	if err != nil {
		return err
	}
	object, err := storage.Download(ctx, backupRun.S3Key)
	if err != nil {
		return fmt.Errorf("download backup archive from customer storage: %w", err)
	}
	archivePath := filepath.Join(workDir, "backup.tar.gz")
	archive, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		object.Close()
		return fmt.Errorf("create downloaded backup archive: %w", err)
	}
	_, copyErr := io.Copy(archive, object)
	bodyCloseErr := object.Close()
	archiveCloseErr := archive.Close()
	for _, copyErr := range []error{copyErr, bodyCloseErr, archiveCloseErr} {
		if copyErr != nil {
			return fmt.Errorf("download backup archive: %w", copyErr)
		}
	}
	extractDir := filepath.Join(workDir, "extracted")
	if err := os.Mkdir(extractDir, 0700); err != nil {
		return fmt.Errorf("create archive extraction directory: %w", err)
	}
	if err := extractArchive(ctx, archivePath, extractDir); err != nil {
		return err
	}
	settingsBytes, err := os.ReadFile(filepath.Join(extractDir, "repository-settings.json"))
	if err != nil {
		return fmt.Errorf("read repository settings from backup: %w", err)
	}
	var settingsSnapshot struct {
		Repository struct {
			Private *bool `json:"private"`
		} `json:"repository"`
		DefaultBranch *string `json:"default_branch"`
	}
	if err := json.Unmarshal(settingsBytes, &settingsSnapshot); err != nil {
		return fmt.Errorf("decode repository settings from backup: %w", err)
	}
	if settingsSnapshot.Repository.Private == nil || settingsSnapshot.DefaultBranch == nil {
		return fmt.Errorf("backup repository settings are incomplete")
	}
	repositoryDir := filepath.Join(extractDir, "repository.git")
	if info, err := os.Stat(filepath.Join(repositoryDir, "HEAD")); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("backup archive does not contain a valid bare Git repository")
	}
	usesLFS, err := repositoryUsesLFS(ctx, repositoryDir)
	if err != nil {
		return err
	}
	if info, statErr := os.Stat(filepath.Join(repositoryDir, "lfs", "objects")); statErr == nil && info.IsDir() {
		usesLFS = true
	}
	if usesLFS {
		if _, err := exec.LookPath("git-lfs"); err != nil {
			return fmt.Errorf("backup contains Git LFS objects but git-lfs is not installed on the restore worker")
		}
	}

	hasWorkflows, err := repositoryHasWorkflows(ctx, repositoryDir)
	if err != nil {
		return err
	}
	if _, _, err := s.restoreInstallations(installation.OrgID, installation.ID, targetInstallation.ID); err != nil {
		return fmt.Errorf("recheck restore installation access: %w", err)
	}
	writeToken, _, err = client.CreateRepositoryRestoreToken(ctx, targetInstallation.InstallationID, target.GitHubRepoID, hasWorkflows)
	if err != nil {
		var apiErr *githubapp.APIError
		if hasWorkflows && errors.As(err, &apiErr) && (apiErr.StatusCode == 403 || apiErr.StatusCode == 422) {
			return fmt.Errorf("backup contains GitHub Actions workflows: grant the GitHub App Workflows read and write permission and approve the updated permissions for this installation before retrying: %w", err)
		}
		return fmt.Errorf("refresh destination-scoped GitHub write token: %w", err)
	}
	targetDetails, err = client.GetRepository(ctx, writeToken, target.FullName)
	if err != nil {
		return err
	}
	if targetDetails.Size != 0 {
		return fmt.Errorf("restore target %s is no longer empty; create a new empty repository and retry", target.FullName)
	}
	if *settingsSnapshot.Repository.Private && !targetDetails.Private {
		return fmt.Errorf("restore target must be private because the source repository is private")
	}
	askPassPath := filepath.Join(workDir, "git-restore-askpass")
	targetURL := "https://github.com/" + target.FullName + ".git"
	gitConfig := fmt.Sprintf("[core]\n\trepositoryformatversion = 0\n\tbare = true\n\tlogallrefupdates = true\n\thooksPath = /dev/null\n[remote \"origin\"]\n\turl = %s\n[lfs]\n\turl = %s/info/lfs\n", targetURL, targetURL)
	if err := os.WriteFile(filepath.Join(repositoryDir, "config"), []byte(gitConfig), 0600); err != nil {
		return fmt.Errorf("write safe Git restore configuration: %w", err)
	}
	if err := runGitWithToken(ctx, repositoryDir, askPassPath, writeToken, "push", "--all", "origin"); err != nil {
		return fmt.Errorf("push Git branches to restore target: %w", err)
	}
	if err := runGitWithToken(ctx, repositoryDir, askPassPath, writeToken, "push", "--tags", "origin"); err != nil {
		return fmt.Errorf("push Git tags to restore target: %w", err)
	}
	if usesLFS {
		if err := runGitWithToken(ctx, repositoryDir, askPassPath, writeToken, "lfs", "push", "--all", "origin"); err != nil {
			return fmt.Errorf("push Git LFS objects to restore target: %w", err)
		}
	}
	// A new repository's reported default branch is the account default
	// (usually "main") until content exists, so align it after pushing.
	if branch := *settingsSnapshot.DefaultBranch; branch != "" && targetDetails.DefaultBranch != branch {
		if err := client.SetDefaultBranch(ctx, targetInstallation.InstallationID, target.GitHubRepoID, target.FullName, branch); err != nil {
			return fmt.Errorf("all branches and tags were restored, but the default branch could not be set to %q (set it manually in the repository settings): %w", branch, err)
		}
	}
	return nil
}

func repositoryHasWorkflows(ctx context.Context, repositoryDir string) (bool, error) {
	command := exec.CommandContext(ctx, "git", "-C", repositoryDir, "rev-list", "--all", "--objects", "--", ".github/workflows")
	command.Env = safeGitEnv()
	output, err := command.Output()
	if err != nil {
		return false, fmt.Errorf("inspect repository history for GitHub Actions workflows: %w", err)
	}
	for _, line := range strings.Split(string(output), "\n") {
		_, objectPath, found := strings.Cut(line, " ")
		if found && strings.HasPrefix(objectPath, ".github/workflows/") {
			return true, nil
		}
	}
	return false, nil
}

// repositoryUsesLFS reports whether any .gitattributes file anywhere in the
// repository's history routes paths through the LFS filter. Checking history
// (not just branch tips) matters because `git lfs fetch --all` must also
// capture objects referenced by older commits.
func repositoryUsesLFS(ctx context.Context, repositoryDir string) (bool, error) {
	list := exec.CommandContext(ctx, "git", "-C", repositoryDir, "rev-list", "--all", "--objects")
	list.Env = safeGitEnv()
	output, err := list.Output()
	if err != nil {
		return false, fmt.Errorf("inspect repository for Git LFS usage: %w", err)
	}
	var attributeObjects []string
	for _, line := range strings.Split(string(output), "\n") {
		objectID, objectPath, found := strings.Cut(line, " ")
		if found && path.Base(objectPath) == ".gitattributes" {
			attributeObjects = append(attributeObjects, objectID)
		}
	}
	if len(attributeObjects) == 0 {
		return false, nil
	}
	read := exec.CommandContext(ctx, "git", "-C", repositoryDir, "cat-file", "--batch")
	read.Env = safeGitEnv()
	read.Stdin = strings.NewReader(strings.Join(attributeObjects, "\n") + "\n")
	contents, err := read.Output()
	if err != nil {
		return false, fmt.Errorf("read .gitattributes history: %w", err)
	}
	return lfsFilterPattern.Match(contents), nil
}

func safeGitEnv() []string {
	return append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
}

func (s *Service) runBackup(ctx context.Context, run *models.GitHubBackupRun) (resultErr error) {
	var repository models.GitHubRepository
	if err := s.db.First(&repository, "id = ?", run.RepositoryID).Error; err != nil {
		return fmt.Errorf("load selected repository: %w", err)
	}
	if !repository.Available || !repository.BackupEnabled {
		return fmt.Errorf("repository backup has been disabled or is no longer available")
	}
	var installation models.GitHubInstallation
	if err := s.db.First(&installation, "id = ?", repository.InstallationID).Error; err != nil {
		return fmt.Errorf("load GitHub installation: %w", err)
	}
	if installation.Status != "active" {
		return fmt.Errorf("GitHub installation is not active")
	}
	if err := RequireRepositoryEntitled(s.db, installation.OrgID, repository.ID); err != nil {
		return err
	}
	var destination models.GitHubStorageDestination
	if err := s.db.Where("org_id = ? AND installation_id = ?", installation.OrgID, installation.ID).
		First(&destination).Error; err != nil {
		return fmt.Errorf("load customer backup storage destination: %w", err)
	}
	if !DestinationResponse(&destination).Configured {
		return ErrDestinationNotConfigured
	}
	defer func() {
		if resultErr != nil {
			resultErr = redactStorageError(resultErr, &destination)
		}
	}()

	client, err := githubapp.NewClient(s.appID, s.appPrivateKey)
	if err != nil {
		return err
	}
	token, _, err := client.CreateRepositoryReadToken(ctx, installation.InstallationID, repository.GitHubRepoID)
	if err != nil {
		return fmt.Errorf("create GitHub installation token: %w", err)
	}
	settings, err := client.RepositorySnapshot(ctx, token, repository.FullName, repository.DefaultBranch)
	if err != nil {
		return fmt.Errorf("fetch repository settings: %w", err)
	}

	workDir, err := os.MkdirTemp("", "vaultpulse-github-backup-*")
	if err != nil {
		return fmt.Errorf("create temporary work directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	repositoryDir := filepath.Join(workDir, "repository.git")
	if err := cloneRepository(ctx, repository.FullName, token, repositoryDir); err != nil {
		return err
	}
	usesLFS, err := repositoryUsesLFS(ctx, repositoryDir)
	if err != nil {
		return err
	}
	if usesLFS {
		if _, err := exec.LookPath("git-lfs"); err != nil {
			return fmt.Errorf("repository uses Git LFS but git-lfs is not installed on the backup worker")
		}
		if err := runGitLFSFetch(ctx, repositoryDir, token); err != nil {
			return err
		}
	}
	metadataPath := filepath.Join(workDir, "repository-settings.json")
	metadataBytes, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("encode repository settings: %w", err)
	}
	if err := os.WriteFile(metadataPath, metadataBytes, 0600); err != nil {
		return fmt.Errorf("write repository settings: %w", err)
	}

	archivePath := filepath.Join(workDir, "backup.tar.gz")
	if err := createArchive(ctx, workDir, archivePath); err != nil {
		return err
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open backup archive: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat backup archive: %w", err)
	}

	storage, err := newArchiveStorage(ctx, &destination)
	if err != nil {
		return err
	}
	key := backupKey(destination.Prefix, installation.AccountLogin, repository.FullName, run.ID)
	err = storage.Upload(ctx, key, file, info.Size(), map[string]string{
		"vaultpulse-org":        installation.OrgID,
		"vaultpulse-repository": repository.FullName,
		"vaultpulse-backup-id":  run.ID,
	})
	if err != nil {
		return fmt.Errorf("upload backup archive to customer storage: %w", err)
	}

	completed := time.Now().UTC()
	if err := s.db.Model(run).Updates(map[string]any{
		"status":       "completed",
		"completed_at": completed,
		"s3_key":       key,
		"size_bytes":   info.Size(),
	}).Error; err != nil {
		return fmt.Errorf("record completed backup run: %w", err)
	}
	if err := s.db.Model(&repository).Updates(map[string]any{
		"last_backup_at": completed,
	}).Error; err != nil {
		log.Printf("Backup %s uploaded but could not update repository last_backup_at: %v", run.ID, err)
	}
	if err := storage.Prune(ctx, installation.AccountLogin, repository.FullName); err != nil {
		log.Printf("Backup %s succeeded but 30-day retention cleanup failed: %v", run.ID, redactStorageError(err, &destination))
	}
	return nil
}

func cloneRepository(ctx context.Context, fullName, token, destination string) error {
	if !validRepositoryName(fullName) {
		return fmt.Errorf("GitHub returned an invalid repository name")
	}
	askPassPath := filepath.Join(filepath.Dir(destination), "git-askpass")
	askPass := "#!/bin/sh\ncase \"$1\" in *Username*) printf '%s\\n' 'x-access-token' ;; *) printf '%s\\n' \"$GITHUB_BACKUP_TOKEN\" ;; esac\n"
	if err := os.WriteFile(askPassPath, []byte(askPass), 0700); err != nil {
		return fmt.Errorf("create temporary Git credential helper: %w", err)
	}
	defer os.Remove(askPassPath)

	command := exec.CommandContext(ctx, "git", "clone", "--mirror",
		"https://github.com/"+fullName+".git", destination)
	command.Env = append(os.Environ(),
		"GIT_ASKPASS="+askPassPath,
		"GIT_TERMINAL_PROMPT=0",
		"GITHUB_BACKUP_TOKEN="+token,
	)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return fmt.Errorf("Git mirror clone failed for %s: %w", fullName, err)
	}
	return nil
}

func runGitLFSFetch(ctx context.Context, repositoryDir, token string) error {
	askPassPath := filepath.Join(filepath.Dir(repositoryDir), "git-lfs-askpass")
	askPass := "#!/bin/sh\ncase \"$1\" in *Username*) printf '%s\\n' 'x-access-token' ;; *) printf '%s\\n' \"$GITHUB_BACKUP_TOKEN\" ;; esac\n"
	if err := os.WriteFile(askPassPath, []byte(askPass), 0700); err != nil {
		return fmt.Errorf("create temporary Git LFS credential helper: %w", err)
	}
	defer os.Remove(askPassPath)
	command := exec.CommandContext(ctx, "git", "-C", repositoryDir, "lfs", "fetch", "--all")
	command.Env = append(os.Environ(),
		"GIT_ASKPASS="+askPassPath,
		"GIT_TERMINAL_PROMPT=0",
		"GITHUB_BACKUP_TOKEN="+token,
	)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return fmt.Errorf("Git LFS object fetch failed: %w", err)
	}
	return nil
}

func runGitWithToken(ctx context.Context, repositoryDir, askPassPath, token string, args ...string) error {
	if _, err := os.Stat(askPassPath); os.IsNotExist(err) {
		askPass := "#!/bin/sh\ncase \"$1\" in *Username*) printf '%s\\n' 'x-access-token' ;; *) printf '%s\\n' \"$GITHUB_BACKUP_TOKEN\" ;; esac\n"
		if err := os.WriteFile(askPassPath, []byte(askPass), 0700); err != nil {
			return fmt.Errorf("create temporary Git restore credential helper: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect temporary Git restore credential helper: %w", err)
	}
	commandArgs := append([]string{"-C", repositoryDir}, args...)
	command := exec.CommandContext(ctx, "git", commandArgs...)
	command.Env = append(os.Environ(),
		"GIT_ASKPASS="+askPassPath,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GITHUB_BACKUP_TOKEN="+token,
	)
	var output gitDiagnosticOutput
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Run(); err != nil {
		details := output.String()
		if token != "" {
			details = strings.ReplaceAll(details, token, "[REDACTED]")
			// The bounded output may end partway through a printed credential.
			for n := len(token) - 1; n > 0; n-- {
				if strings.HasSuffix(details, token[:n]) {
					details = strings.TrimSuffix(details, token[:n]) + "[REDACTED]"
					break
				}
			}
		}
		details = strings.TrimSpace(details)
		if details != "" {
			return fmt.Errorf("Git command %q failed: %w: %s", args[0], err, details)
		}
		return fmt.Errorf("Git command %q failed: %w", args[0], err)
	}
	return nil
}

type gitDiagnosticOutput struct {
	bytes.Buffer
}

func (output *gitDiagnosticOutput) Write(p []byte) (int, error) {
	const limit = 16 * 1024
	n := len(p)
	if remaining := limit - output.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = output.Buffer.Write(p)
	}
	return n, nil
}

func createArchive(ctx context.Context, root, archivePath string) error {
	file, err := os.Create(archivePath)
	if err != nil {
		return fmt.Errorf("create backup archive: %w", err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	walkErr := filepath.WalkDir(root, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if filePath == archivePath {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, filePath)
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(relative)
		if err := tarWriter.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		input, err := os.Open(filePath)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tarWriter, input)
		closeErr := input.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	tarErr := tarWriter.Close()
	gzipErr := gzipWriter.Close()
	fileErr := file.Close()
	for _, err := range []error{walkErr, tarErr, gzipErr, fileErr} {
		if err != nil {
			return fmt.Errorf("write backup archive: %w", err)
		}
	}
	return nil
}

func extractArchive(ctx context.Context, archivePath, destination string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open backup archive for restore: %w", err)
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("read backup archive compression: %w", err)
	}
	defer gzipReader.Close()
	tarReader := tar.NewReader(gzipReader)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := tarReader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read backup archive entry: %w", err)
		}
		if filepath.IsAbs(filepath.FromSlash(header.Name)) {
			return fmt.Errorf("backup archive contains an absolute path")
		}
		cleanName := filepath.Clean(filepath.FromSlash(header.Name))
		if cleanName == "." && header.Typeflag == tar.TypeDir {
			continue
		}
		if cleanName == ".." || strings.HasPrefix(cleanName, ".."+string(filepath.Separator)) {
			return fmt.Errorf("backup archive contains a path outside its extraction directory")
		}
		targetPath := filepath.Join(destination, cleanName)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0700); err != nil {
				return fmt.Errorf("create restored directory: %w", err)
			}
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 {
				return fmt.Errorf("backup archive contains a negative file size")
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
				return fmt.Errorf("create restored file directory: %w", err)
			}
			output, err := os.OpenFile(targetPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return fmt.Errorf("create restored file: %w", err)
			}
			_, copyErr := io.CopyN(output, tarReader, header.Size)
			closeErr := output.Close()
			if copyErr != nil {
				return fmt.Errorf("extract backup file: %w", copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close restored file: %w", closeErr)
			}
		default:
			return fmt.Errorf("backup archive contains an unsupported file type")
		}
	}
}

func pruneExpiredBackups(ctx context.Context, storage *s3.Client, destination *models.GitHubStorageDestination, accountLogin, fullName string) error {
	cutoff := time.Now().UTC().Add(-time.Duration(destination.RetentionDays) * 24 * time.Hour)
	prefix := path.Join(destination.Prefix, "github", accountLogin, strings.ReplaceAll(fullName, "/", "--")) + "/"
	paginator := s3.NewListObjectVersionsPaginator(storage, &s3.ListObjectVersionsInput{
		Bucket: aws.String(destination.Bucket),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list expired S3 backup versions: %w", err)
		}
		objects := make([]types.ObjectIdentifier, 0, len(page.Versions)+len(page.DeleteMarkers))
		for _, version := range page.Versions {
			if version.LastModified != nil && version.LastModified.Before(cutoff) {
				objects = append(objects, types.ObjectIdentifier{Key: version.Key, VersionId: version.VersionId})
			}
		}
		for _, marker := range page.DeleteMarkers {
			if marker.LastModified != nil && marker.LastModified.Before(cutoff) {
				objects = append(objects, types.ObjectIdentifier{Key: marker.Key, VersionId: marker.VersionId})
			}
		}
		for start := 0; start < len(objects); start += 1000 {
			end := min(start+1000, len(objects))
			result, err := storage.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: aws.String(destination.Bucket),
				Delete: &types.Delete{Objects: objects[start:end], Quiet: aws.Bool(true)},
			})
			if err != nil {
				return fmt.Errorf("delete expired S3 backup versions: %w", err)
			}
			if len(result.Errors) > 0 {
				return fmt.Errorf("delete expired S3 backup versions: %d objects failed; first error %s: %s",
					len(result.Errors), aws.ToString(result.Errors[0].Code), aws.ToString(result.Errors[0].Message))
			}
		}
	}
	return nil
}

func newS3Client(ctx context.Context, destination *models.GitHubStorageDestination) (*s3.Client, error) {
	options := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(destination.Region)}
	if destination.AuthType == "access_keys" {
		if destination.AccessKeyID == "" || destination.SecretAccessKey == "" {
			return nil, fmt.Errorf("S3 access-key credentials are not configured")
		}
		options = append(options, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(destination.AccessKeyID.String(), destination.SecretAccessKey.String(), "")))
	} else if destination.AuthType != "" && destination.AuthType != "role" {
		return nil, fmt.Errorf("unsupported S3 authentication type")
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load AWS credentials for S3: %w", err)
	}
	if destination.AuthType != "access_keys" {
		stsClient := sts.NewFromConfig(cfg)
		provider := stscreds.NewAssumeRoleProvider(stsClient, destination.RoleARN, func(options *stscreds.AssumeRoleOptions) {
			options.ExternalID = aws.String(destination.ExternalID.String())
			options.RoleSessionName = "VaultBackupGitHubBackup"
			options.Duration = 30 * time.Minute
		})
		cfg.Credentials = aws.NewCredentialsCache(provider)
	}
	return s3.NewFromConfig(cfg), nil
}

func validateDestination(ctx context.Context, destination *models.GitHubStorageDestination) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = redactStorageError(resultErr, destination)
		}
	}()
	storage, err := newArchiveStorage(ctx, destination)
	if err != nil {
		return err
	}
	return storage.Validate(ctx)
}

func validateS3Destination(ctx context.Context, client *s3.Client, destination *models.GitHubStorageDestination) error {
	key := path.Join(destination.Prefix, "github", ".vaultpulse-connection-test-"+uuid.NewString())
	uploaded, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:               aws.String(destination.Bucket),
		Key:                  aws.String(key),
		Body:                 strings.NewReader("Vault Backup S3 destination check"),
		ServerSideEncryption: types.ServerSideEncryptionAes256,
	})
	if err != nil {
		return fmt.Errorf("S3 write test failed (check the role trust policy and PutObject permission): %w", err)
	}
	_, listErr := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{
		Bucket:  aws.String(destination.Bucket),
		Prefix:  aws.String(key),
		MaxKeys: aws.Int32(1),
	})
	probe, readErr := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(destination.Bucket),
		Key:    aws.String(key),
	})
	if readErr == nil {
		readErr = probe.Body.Close()
	}
	_, deleteErr := client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket:    aws.String(destination.Bucket),
		Key:       aws.String(key),
		VersionId: uploaded.VersionId,
	})
	if readErr != nil {
		if deleteErr != nil {
			return fmt.Errorf("S3 read permission test failed: %w (probe cleanup also failed: %v)", readErr, deleteErr)
		}
		return fmt.Errorf("S3 read permission test failed (check s3:GetObject): %w", readErr)
	}
	if listErr != nil {
		if deleteErr != nil {
			return fmt.Errorf("S3 version-list permission test failed: %w (probe cleanup also failed: %v)", listErr, deleteErr)
		}
		return fmt.Errorf("S3 version-list permission test failed (check s3:ListBucketVersions): %w", listErr)
	}
	if deleteErr != nil {
		return fmt.Errorf("S3 probe write succeeded but exact-version cleanup failed (check s3:DeleteObjectVersion): %w", deleteErr)
	}
	return nil
}

func redactStorageError(err error, destination *models.GitHubStorageDestination) error {
	message := err.Error()
	for _, credential := range []secure.EncryptedString{destination.AccessKeyID, destination.SecretAccessKey, destination.AzureClientSecret} {
		if credential != "" {
			message = strings.ReplaceAll(message, credential.String(), "[REDACTED]")
		}
	}
	return errors.New(message)
}

func backupKey(prefix, accountLogin, fullName, runID string) string {
	repositoryPath := strings.ReplaceAll(fullName, "/", "--")
	return path.Join(prefix, "github", accountLogin, repositoryPath, time.Now().UTC().Format("2006/01/02"), runID+".tar.gz")
}

func validRepositoryName(fullName string) bool {
	parts := strings.Split(fullName, "/")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
		for _, character := range part {
			if (character < 'a' || character > 'z') &&
				(character < 'A' || character > 'Z') &&
				(character < '0' || character > '9') &&
				character != '-' && character != '_' && character != '.' {
				return false
			}
		}
	}
	return true
}

func validBucketName(bucket string) bool {
	if len(bucket) < 3 || len(bucket) > 63 || bucket[0] == '.' || bucket[0] == '-' || bucket[len(bucket)-1] == '.' || bucket[len(bucket)-1] == '-' {
		return false
	}
	if strings.Contains(bucket, "..") || ipBucketPattern.MatchString(bucket) {
		return false
	}
	for _, character := range bucket {
		if (character < 'a' || character > 'z') &&
			(character < '0' || character > '9') &&
			character != '.' && character != '-' {
			return false
		}
	}
	return true
}

func safeError(err error) string {
	message := strings.TrimSpace(err.Error())
	if len(message) > 1000 {
		message = message[:1000]
	}
	return message
}

// SyncRepositories replaces an installation's repository inventory with the
// list GitHub returned, preserving each repository's backup selection.
func SyncRepositories(db *gorm.DB, installationID string, repositories []githubapp.Repository) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.GitHubRepository{}).
			Where("installation_id = ?", installationID).
			Update("available", false).Error; err != nil {
			return err
		}
		for _, repository := range repositories {
			if _, err := upsertRepository(tx, installationID, repository); err != nil {
				return err
			}
		}
		return nil
	})
}

// ErrInstallationBusy means a backup or restore is mid-flight; removing the
// installation then would leave the worker writing to rows that no longer exist.
var ErrInstallationBusy = errors.New("a backup or restore is running, or a bulk restore is queued for this connection; wait for it to finish before removing it")

// RemoveInstallation deletes a GitHub connection and its Vault Backup records:
// repositories, run history, and S3 destination settings. Backup archives in
// the customer's bucket are not touched.
func RemoveInstallation(db *gorm.DB, orgID, installationID string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var installation models.GitHubInstallation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND org_id = ?", installationID, orgID).
			First(&installation).Error; err != nil {
			return err
		}
		repositoryIDs := tx.Model(&models.GitHubRepository{}).Select("id").Where("installation_id = ?", installation.ID)
		backupRunIDs := tx.Model(&models.GitHubBackupRun{}).Select("id").Where("repository_id IN (?)", repositoryIDs)

		// Lock pending/running jobs so a worker cannot claim one mid-removal.
		var backups []models.GitHubBackupRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("repository_id IN (?) AND status IN ?", repositoryIDs, []string{"pending", "running"}).
			Find(&backups).Error; err != nil {
			return err
		}
		var restores []models.GitHubRestoreRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("(target_repository_id IN (?) OR backup_run_id IN (?) OR bulk_target_installation_id = ?) AND status IN ?", repositoryIDs, backupRunIDs, installation.ID, []string{"pending", "running"}).
			Find(&restores).Error; err != nil {
			return err
		}
		for _, run := range backups {
			if run.Status == "running" {
				return ErrInstallationBusy
			}
		}
		for _, run := range restores {
			if run.Status == "running" || run.BulkBatchID != "" {
				return ErrInstallationBusy
			}
		}

		if err := tx.Where("target_repository_id IN (?) OR backup_run_id IN (?) OR bulk_target_installation_id = ?", repositoryIDs, backupRunIDs, installation.ID).
			Delete(&models.GitHubRestoreRun{}).Error; err != nil {
			return err
		}
		if err := tx.Where("repository_id IN (?)", repositoryIDs).Delete(&models.GitHubBackupRun{}).Error; err != nil {
			return err
		}
		if err := tx.Where("installation_id = ?", installation.ID).Delete(&models.GitHubRepository{}).Error; err != nil {
			return err
		}
		if err := tx.Where("installation_id = ?", installation.ID).Delete(&models.GitHubStorageDestination{}).Error; err != nil {
			return err
		}
		return tx.Delete(&installation).Error
	})
}
