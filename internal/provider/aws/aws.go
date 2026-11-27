package aws

import (
	"context"
	"fmt"
	"time"

	awsConfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/backup"
	backupTypes "github.com/aws/aws-sdk-go-v2/service/backup/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/provider"
)

type AWSBackupProvider struct {
	account      models.CloudAccount
	backupClient *backup.Client
	stsClient    *sts.Client
}

// NewAWSBackupProvider creates an AWS Backup client based on account auth configuration
func NewAWSBackupProvider(ctx context.Context, account models.CloudAccount) (provider.CloudBackupProvider, error) {
	region := account.Region
	if region == "" {
		region = "us-east-1"
	}

	var optFns []func(*awsConfig.LoadOptions) error
	optFns = append(optFns, awsConfig.WithRegion(region))

	switch account.AuthType {
	case models.AuthTypeStaticKey:
		if account.AccessKeyID != "" && account.SecretKey != "" {
			optFns = append(optFns, awsConfig.WithCredentialsProvider(
				credentials.NewStaticCredentialsProvider(account.AccessKeyID.String(), account.SecretKey.String(), ""),
			))
		}
	}

	cfg, err := awsConfig.LoadDefaultConfig(ctx, optFns...)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	stsClient := sts.NewFromConfig(cfg)

	// If using IAM Role assumption (e.g. OIDC or Cross-Account AssumeRole)
	if account.AuthType == models.AuthTypeAssumeRole || account.AuthType == models.AuthTypeOIDC {
		if account.RoleARN != "" {
			roleProvider := stscreds.NewAssumeRoleProvider(stsClient, account.RoleARN, func(o *stscreds.AssumeRoleOptions) {
				if account.ExternalID != "" {
					o.ExternalID = &account.ExternalID
				}
				o.RoleSessionName = "CloudBackupDashboardSession"
			})
			cfg.Credentials = roleProvider
			stsClient = sts.NewFromConfig(cfg)
		}
	}

	backupClient := backup.NewFromConfig(cfg)

	return &AWSBackupProvider{
		account:      account,
		backupClient: backupClient,
		stsClient:    stsClient,
	}, nil
}

// ValidateConnection checks if STS caller identity can be resolved
func (p *AWSBackupProvider) ValidateConnection(ctx context.Context) (string, error) {
	resp, err := p.stsClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("AWS auth validation failed: %w", err)
	}
	if resp.Account != nil {
		return *resp.Account, nil
	}
	return "unknown", nil
}

// ListBackupPlans retrieves active backup plans
func (p *AWSBackupProvider) ListBackupPlans(ctx context.Context) ([]models.BackupPlan, error) {
	out, err := p.backupClient.ListBackupPlans(ctx, &backup.ListBackupPlansInput{})
	if err != nil {
		return nil, fmt.Errorf("failed to list backup plans: %w", err)
	}

	var results []models.BackupPlan
	for _, plan := range out.BackupPlansList {
		id := ""
		if plan.BackupPlanId != nil {
			id = *plan.BackupPlanId
		}
		name := ""
		if plan.BackupPlanName != nil {
			name = *plan.BackupPlanName
		}
		versionID := ""
		if plan.VersionId != nil {
			versionID = *plan.VersionId
		}
		var creationDate time.Time
		if plan.CreationDate != nil {
			creationDate = *plan.CreationDate
		}

		result := models.BackupPlan{
			ID:           id,
			Name:         name,
			Provider:     "aws",
			AccountID:    p.account.AccountID,
			Region:       p.account.Region,
			VersionID:    versionID,
			CreationDate: creationDate,
		}

		// Enrich with rule/schedule/retention details. Best-effort: if this
		// fails (e.g. transient throttling) we still return the plan summary.
		if id != "" {
			if detail, err := p.backupClient.GetBackupPlan(ctx, &backup.GetBackupPlanInput{BackupPlanId: &id}); err == nil && detail.BackupPlan != nil {
				result.Rules = make([]models.BackupRuleInfo, 0, len(detail.BackupPlan.Rules))
				for _, rule := range detail.BackupPlan.Rules {
					ruleInfo := models.BackupRuleInfo{
						RuleName:     safeString(rule.RuleName),
						TargetVault:  safeString(rule.TargetBackupVaultName),
						ScheduleCron: safeString(rule.ScheduleExpression),
					}
					if rule.StartWindowMinutes != nil {
						ruleInfo.StartWindowMinutes = *rule.StartWindowMinutes
					}
					if rule.CompletionWindowMinutes != nil {
						ruleInfo.CompletionWindowMinutes = *rule.CompletionWindowMinutes
					}
					if rule.Lifecycle != nil {
						if rule.Lifecycle.MoveToColdStorageAfterDays != nil {
							ruleInfo.MoveToColdStorageAfterDays = *rule.Lifecycle.MoveToColdStorageAfterDays
						}
						if rule.Lifecycle.DeleteAfterDays != nil {
							ruleInfo.DeleteAfterDays = *rule.Lifecycle.DeleteAfterDays
						}
					}
					result.Rules = append(result.Rules, ruleInfo)
				}
				result.RulesCount = len(result.Rules)
				// Surface the first rule's schedule/vault/retention as the
				// plan-level defaults shown in list views.
				if len(result.Rules) > 0 {
					result.TargetVault = result.Rules[0].TargetVault
					result.ScheduleCron = result.Rules[0].ScheduleCron
					result.DeleteAfterDays = result.Rules[0].DeleteAfterDays
				}
			}
		}

		results = append(results, result)
	}

	return results, nil
}

// ListBackupJobs retrieves jobs with optional status filter
func (p *AWSBackupProvider) ListBackupJobs(ctx context.Context, state string, maxResults int32) ([]models.BackupJob, error) {
	input := &backup.ListBackupJobsInput{}
	if maxResults > 0 {
		input.MaxResults = &maxResults
	}
	if state != "" {
		input.ByState = backupTypes.BackupJobState(state)
	}

	out, err := p.backupClient.ListBackupJobs(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("failed to list backup jobs: %w", err)
	}

	var results []models.BackupJob
	for _, job := range out.BackupJobs {
		var planID string
		if job.CreatedBy != nil {
			planID = safeString(job.CreatedBy.BackupPlanId)
		}
		j := models.BackupJob{
			ID:                safeString(job.BackupJobId),
			AccountID:         safeString(job.AccountId),
			BackupPlanID:      planID,
			BackupVaultName:   safeString(job.BackupVaultName),
			ResourceArn:       safeString(job.ResourceArn),
			ResourceType:      safeString(job.ResourceType),
			State:             string(job.State),
			PercentDone:       safeString(job.PercentDone),
			BackupSizeInBytes: job.BackupSizeInBytes,
			StatusMessage:     safeString(job.StatusMessage),
		}
		if job.CreationDate != nil {
			j.CreatedAt = *job.CreationDate
		}
		if job.CompletionDate != nil {
			j.CompletionDate = job.CompletionDate
		}
		results = append(results, j)
	}

	return results, nil
}

// ListRecoveryPoints retrieves snapshots in a given vault
func (p *AWSBackupProvider) ListRecoveryPoints(ctx context.Context, vaultName string) ([]models.RecoveryPoint, error) {
	out, err := p.backupClient.ListRecoveryPointsByBackupVault(ctx, &backup.ListRecoveryPointsByBackupVaultInput{
		BackupVaultName: &vaultName,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list recovery points for vault %s: %w", vaultName, err)
	}

	var results []models.RecoveryPoint
	for _, rp := range out.RecoveryPoints {
		r := models.RecoveryPoint{
			RecoveryPointArn:  safeString(rp.RecoveryPointArn),
			BackupVaultName:   safeString(rp.BackupVaultName),
			ResourceArn:       safeString(rp.ResourceArn),
			ResourceType:      safeString(rp.ResourceType),
			Status:            string(rp.Status),
			BackupSizeInBytes: rp.BackupSizeInBytes,
		}
		if rp.CreationDate != nil {
			r.CreationDate = *rp.CreationDate
		}
		results = append(results, r)
	}

	return results, nil
}

func safeString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
