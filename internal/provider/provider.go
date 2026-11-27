package provider

import (
	"context"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
)

// CloudBackupProvider defines the interface for cloud backup services
type CloudBackupProvider interface {
	// ValidateConnection tests if credentials / role assumption works
	ValidateConnection(ctx context.Context) (accountID string, err error)

	// ListBackupPlans retrieves configured backup plans
	ListBackupPlans(ctx context.Context) ([]models.BackupPlan, error)

	// ListBackupJobs retrieves backup executions with filtering
	ListBackupJobs(ctx context.Context, state string, maxResults int32) ([]models.BackupJob, error)

	// ListRecoveryPoints retrieves snapshots/recovery points from a vault
	ListRecoveryPoints(ctx context.Context, vaultName string) ([]models.RecoveryPoint, error)
}
