package gcp

import (
	"context"
	"errors"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/provider"
)

type GCPBackupProvider struct {
	account models.CloudAccount
}

func NewGCPBackupProvider(account models.CloudAccount) provider.CloudBackupProvider {
	return &GCPBackupProvider{account: account}
}

func (p *GCPBackupProvider) ValidateConnection(ctx context.Context) (string, error) {
	return "", errors.New("GCP Backup integration coming soon")
}

func (p *GCPBackupProvider) ListBackupPlans(ctx context.Context) ([]models.BackupPlan, error) {
	return []models.BackupPlan{}, nil
}

func (p *GCPBackupProvider) ListBackupJobs(ctx context.Context, state string, maxResults int32) ([]models.BackupJob, error) {
	return []models.BackupJob{}, nil
}

func (p *GCPBackupProvider) ListRecoveryPoints(ctx context.Context, vaultName string) ([]models.RecoveryPoint, error) {
	return []models.RecoveryPoint{}, nil
}
