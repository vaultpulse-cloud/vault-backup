// Package azure implements the CloudBackupProvider interface on top of Azure
// Recovery Services (Azure Backup).
//
// Concept mapping between AWS Backup and Azure Backup:
//
//	AWS Backup Vault      -> Recovery Services Vault
//	AWS Backup Plan       -> Backup (protection) Policy
//	AWS Backup Rule       -> Policy schedule + retention pair
//	AWS Backup Job        -> Backup Job
//	AWS Recovery Point    -> Recovery Point
//	AWS ARN               -> Azure Resource ID
//
// Azure scopes almost every backup operation to a (vault, resource group)
// pair rather than to a flat regional namespace like AWS does, so most calls
// here first enumerate the vaults in the subscription and then fan out.
package azure

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/recoveryservices/armrecoveryservices"
	backup "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/recoveryservices/armrecoveryservicesbackup/v4"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/kamilczarnecki/cloudbackup/internal/provider"
)

// maxVaultFanout caps how many vaults a single list call will walk. Azure
// subscriptions can hold a large number of vaults and each one costs an extra
// round trip, so we bound the work to keep dashboard requests responsive.
const maxVaultFanout = 25

type AzureBackupProvider struct {
	account        models.CloudAccount
	subscriptionID string
	cred           azcore.TokenCredential

	vaultsClient        *armrecoveryservices.VaultsClient
	policiesClient      *backup.BackupPoliciesClient
	jobsClient          *backup.BackupJobsClient
	protectedItems      *backup.BackupProtectedItemsClient
	recoveryPointClient *backup.RecoveryPointsClient
}

// vaultRef identifies a Recovery Services Vault. Azure needs both the vault
// name and its resource group for every subsequent data-plane call.
type vaultRef struct {
	Name          string
	ResourceGroup string
	Location      string
	ID            string
}

// NewAzureBackupProvider builds an Azure Backup client from the stored account
// credentials. AccessKeyID/SecretKey carry the service principal's client ID
// and client secret (see models.CloudAccount for why those columns are reused).
func NewAzureBackupProvider(ctx context.Context, account models.CloudAccount) (provider.CloudBackupProvider, error) {
	if account.SubscriptionID == "" {
		return nil, fmt.Errorf("azure: subscription ID is required")
	}
	if account.TenantID == "" {
		return nil, fmt.Errorf("azure: tenant ID is required")
	}

	cred, err := buildCredential(account)
	if err != nil {
		return nil, err
	}

	p := &AzureBackupProvider{
		account:        account,
		subscriptionID: account.SubscriptionID,
		cred:           cred,
	}

	if p.vaultsClient, err = armrecoveryservices.NewVaultsClient(account.SubscriptionID, cred, nil); err != nil {
		return nil, fmt.Errorf("azure: failed to create vaults client: %w", err)
	}
	if p.policiesClient, err = backup.NewBackupPoliciesClient(account.SubscriptionID, cred, nil); err != nil {
		return nil, fmt.Errorf("azure: failed to create backup policies client: %w", err)
	}
	if p.jobsClient, err = backup.NewBackupJobsClient(account.SubscriptionID, cred, nil); err != nil {
		return nil, fmt.Errorf("azure: failed to create backup jobs client: %w", err)
	}
	if p.protectedItems, err = backup.NewBackupProtectedItemsClient(account.SubscriptionID, cred, nil); err != nil {
		return nil, fmt.Errorf("azure: failed to create protected items client: %w", err)
	}
	if p.recoveryPointClient, err = backup.NewRecoveryPointsClient(account.SubscriptionID, cred, nil); err != nil {
		return nil, fmt.Errorf("azure: failed to create recovery points client: %w", err)
	}

	return p, nil
}

// buildCredential selects the Entra ID credential flow matching the account's
// configured auth type.
func buildCredential(account models.CloudAccount) (azcore.TokenCredential, error) {
	switch account.AuthType {
	case models.AuthTypeWorkloadIdentity, models.AuthTypeOIDC:
		// Federated credentials: the workload's projected service account
		// token is exchanged for an Entra ID token. No secret is stored.
		cred, err := azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
			TenantID: account.TenantID,
			ClientID: account.AccessKeyID.String(),
		})
		if err != nil {
			return nil, fmt.Errorf("azure: failed to create workload identity credential: %w", err)
		}
		return cred, nil

	case models.AuthTypeServicePrincipal, models.AuthTypeStaticKey:
		if account.AccessKeyID == "" || account.SecretKey == "" {
			return nil, fmt.Errorf("azure: client ID and client secret are required for service principal auth")
		}
		cred, err := azidentity.NewClientSecretCredential(account.TenantID, account.AccessKeyID.String(), account.SecretKey.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("azure: failed to create client secret credential: %w", err)
		}
		return cred, nil

	default:
		return nil, fmt.Errorf("azure: unsupported auth type %q", account.AuthType)
	}
}

// ValidateConnection verifies the credentials can actually reach ARM by
// listing Recovery Services vaults in the subscription, and returns the
// subscription ID as the canonical account identifier.
func (p *AzureBackupProvider) ValidateConnection(ctx context.Context) (string, error) {
	pager := p.vaultsClient.NewListBySubscriptionIDPager(nil)
	if pager.More() {
		// A successful first page proves both authentication and that the
		// principal holds at least reader rights on the subscription.
		if _, err := pager.NextPage(ctx); err != nil {
			return "", fmt.Errorf("azure auth validation failed: %w", err)
		}
	}
	return p.subscriptionID, nil
}

// listVaults enumerates Recovery Services vaults across the subscription,
// filtered to the account's configured region when one is set.
func (p *AzureBackupProvider) listVaults(ctx context.Context) ([]vaultRef, error) {
	var vaults []vaultRef
	region := normalizeRegion(p.account.Region)

	pager := p.vaultsClient.NewListBySubscriptionIDPager(nil)
	for pager.More() && len(vaults) < maxVaultFanout {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("azure: failed to list recovery services vaults: %w", err)
		}
		for _, v := range page.Value {
			if v == nil || v.ID == nil || v.Name == nil {
				continue
			}
			loc := normalizeRegion(safeString(v.Location))
			if region != "" && loc != region {
				continue
			}
			rg := resourceGroupFromID(*v.ID)
			if rg == "" {
				continue
			}
			vaults = append(vaults, vaultRef{
				Name:          *v.Name,
				ResourceGroup: rg,
				Location:      loc,
				ID:            *v.ID,
			})
			if len(vaults) >= maxVaultFanout {
				break
			}
		}
	}

	return vaults, nil
}

// ListBackupPlans maps Azure backup protection policies onto BackupPlan.
func (p *AzureBackupProvider) ListBackupPlans(ctx context.Context) ([]models.BackupPlan, error) {
	vaults, err := p.listVaults(ctx)
	if err != nil {
		return nil, err
	}

	results := make([]models.BackupPlan, 0)
	var firstErr error

	for _, v := range vaults {
		pager := p.policiesClient.NewListPager(v.Name, v.ResourceGroup, nil)
		for pager.More() {
			page, err := pager.NextPage(ctx)
			if err != nil {
				// One inaccessible vault shouldn't blank the whole dashboard.
				if firstErr == nil {
					firstErr = fmt.Errorf("azure: failed to list policies in vault %s: %w", v.Name, err)
				}
				break
			}
			for _, item := range page.Value {
				if item == nil {
					continue
				}
				results = append(results, p.mapPolicy(item, v))
			}
		}
	}

	if len(results) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return results, nil
}

// mapPolicy converts a single Azure protection policy into a BackupPlan,
// synthesising a rule from the policy's schedule and retention settings.
func (p *AzureBackupProvider) mapPolicy(item *backup.ProtectionPolicyResource, v vaultRef) models.BackupPlan {
	plan := models.BackupPlan{
		ID:          safeString(item.ID),
		Name:        safeString(item.Name),
		Provider:    string(models.ProviderAzure),
		AccountID:   p.subscriptionID,
		Region:      v.Location,
		TargetVault: v.Name,
	}

	rule := models.BackupRuleInfo{
		RuleName:    safeString(item.Name),
		TargetVault: v.Name,
	}

	switch pol := item.Properties.(type) {
	case *backup.AzureIaaSVMProtectionPolicy:
		rule.ScheduleCron = describeSchedule(pol.SchedulePolicy)
		rule.DeleteAfterDays = retentionDays(pol.RetentionPolicy)
		if pol.InstantRpRetentionRangeInDays != nil {
			rule.MoveToColdStorageAfterDays = int64(*pol.InstantRpRetentionRangeInDays)
		}
	case *backup.AzureFileShareProtectionPolicy:
		rule.ScheduleCron = describeSchedule(pol.SchedulePolicy)
		rule.DeleteAfterDays = retentionDays(pol.RetentionPolicy)
	case *backup.AzureVMWorkloadProtectionPolicy:
		// Workload policies carry one sub-policy per backup type
		// (Full / Differential / Log); surface the Full schedule.
		for _, sub := range pol.SubProtectionPolicy {
			if sub == nil {
				continue
			}
			if strings.EqualFold(safeString((*string)(sub.PolicyType)), "Full") {
				rule.ScheduleCron = describeSchedule(sub.SchedulePolicy)
				rule.DeleteAfterDays = retentionDays(sub.RetentionPolicy)
				break
			}
		}
	case *backup.AzureSQLProtectionPolicy:
		rule.DeleteAfterDays = retentionDays(pol.RetentionPolicy)
	}

	plan.Rules = []models.BackupRuleInfo{rule}
	plan.RulesCount = 1
	plan.ScheduleCron = rule.ScheduleCron
	plan.DeleteAfterDays = rule.DeleteAfterDays

	return plan
}

// ListBackupJobs maps Azure backup jobs onto BackupJob, translating Azure job
// statuses into the AWS-derived state vocabulary the frontend already uses.
func (p *AzureBackupProvider) ListBackupJobs(ctx context.Context, state string, maxResults int32) ([]models.BackupJob, error) {
	vaults, err := p.listVaults(ctx)
	if err != nil {
		return nil, err
	}

	limit := int(maxResults)
	if limit <= 0 {
		limit = 100
	}

	results := make([]models.BackupJob, 0, limit)
	var firstErr error

	for _, v := range vaults {
		if len(results) >= limit {
			break
		}
		pager := p.jobsClient.NewListPager(v.Name, v.ResourceGroup, nil)
		for pager.More() && len(results) < limit {
			page, err := pager.NextPage(ctx)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("azure: failed to list jobs in vault %s: %w", v.Name, err)
				}
				break
			}
			for _, item := range page.Value {
				if item == nil || item.Properties == nil {
					continue
				}
				job := p.mapJob(item, v)
				if state != "" && !strings.EqualFold(job.State, state) {
					continue
				}
				results = append(results, job)
				if len(results) >= limit {
					break
				}
			}
		}
	}

	if len(results) == 0 && firstErr != nil {
		return nil, firstErr
	}

	// Newest first, matching how AWS returns jobs.
	sort.Slice(results, func(i, j int) bool {
		return results[i].CreatedAt.After(results[j].CreatedAt)
	})

	return results, nil
}

func (p *AzureBackupProvider) mapJob(item *backup.JobResource, v vaultRef) models.BackupJob {
	base := item.Properties.GetJob()

	job := models.BackupJob{
		ID:              safeString(item.ID),
		AccountID:       p.subscriptionID,
		BackupVaultName: v.Name,
		ResourceType:    safeString((*string)(base.BackupManagementType)),
		State:           mapJobStatus(safeString(base.Status)),
		StatusMessage:   safeString(base.Operation),
	}

	// Azure identifies the protected entity by friendly name on the base job;
	// the concrete job types below refine the resource type when available.
	job.ResourceArn = safeString(base.EntityFriendlyName)

	if base.StartTime != nil {
		job.CreatedAt = *base.StartTime
	}
	if base.EndTime != nil {
		job.CompletionDate = base.EndTime
	}

	switch j := item.Properties.(type) {
	case *backup.AzureIaaSVMJob:
		job.ResourceType = "Microsoft.Compute/virtualMachines"
		if j.ExtendedInfo != nil {
			if j.ExtendedInfo.ProgressPercentage != nil {
				job.PercentDone = fmt.Sprintf("%.0f", *j.ExtendedInfo.ProgressPercentage)
			}
			if msg := extendedPropertyMessage(j.ExtendedInfo.PropertyBag); msg != "" {
				job.StatusMessage = msg
			}
		}
	case *backup.AzureStorageJob:
		job.ResourceType = "Microsoft.Storage/storageAccounts"
		if j.ExtendedInfo != nil {
			if msg := extendedPropertyMessage(j.ExtendedInfo.PropertyBag); msg != "" {
				job.StatusMessage = msg
			}
		}
	case *backup.AzureWorkloadJob:
		if j.WorkloadType != nil {
			job.ResourceType = *j.WorkloadType
		}
		if j.ExtendedInfo != nil {
			if msg := extendedPropertyMessage(j.ExtendedInfo.PropertyBag); msg != "" {
				job.StatusMessage = msg
			}
		}
	}

	// Completed jobs with no reported progress are, by definition, at 100%.
	if job.PercentDone == "" && job.State == "COMPLETED" {
		job.PercentDone = "100"
	}

	return job
}

// ListRecoveryPoints returns recovery points for every protected item in the
// named Recovery Services Vault. An empty vaultName scans every vault the
// account can see, which is how the dashboard requests an unfiltered view.
func (p *AzureBackupProvider) ListRecoveryPoints(ctx context.Context, vaultName string) ([]models.RecoveryPoint, error) {
	vaults, err := p.listVaults(ctx)
	if err != nil {
		return nil, err
	}

	if vaultName != "" {
		var matched []vaultRef
		for _, v := range vaults {
			if strings.EqualFold(v.Name, vaultName) {
				matched = append(matched, v)
				break
			}
		}
		if len(matched) == 0 {
			return nil, fmt.Errorf("azure: recovery services vault %q not found in subscription %s", vaultName, p.subscriptionID)
		}
		vaults = matched
	}

	results := make([]models.RecoveryPoint, 0)
	var firstErr error

	for _, vault := range vaults {
		items, err := p.listProtectedItems(ctx, vault)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		for _, item := range items {
			fabric, container, protectedItem := parseProtectedItemID(item.id)
			if fabric == "" || container == "" || protectedItem == "" {
				continue
			}

			pager := p.recoveryPointClient.NewListPager(vault.Name, vault.ResourceGroup, fabric, container, protectedItem, nil)
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("azure: failed to list recovery points for %s: %w", protectedItem, err)
					}
					break
				}
				for _, rp := range page.Value {
					if rp == nil || rp.Properties == nil {
						continue
					}
					results = append(results, models.RecoveryPoint{
						RecoveryPointArn: safeString(rp.ID),
						BackupVaultName:  vault.Name,
						ResourceArn:      item.sourceResourceID,
						ResourceType:     item.workloadType,
						Status:           recoveryPointStatus(rp.Properties),
						CreationDate:     recoveryPointTime(rp.Properties),
					})
				}
			}
		}
	}

	if len(results) == 0 && firstErr != nil {
		return nil, firstErr
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].CreationDate.After(results[j].CreationDate)
	})

	return results, nil
}

// protectedItemRef holds the pieces of a protected item needed to enumerate
// and describe its recovery points.
type protectedItemRef struct {
	id               string
	sourceResourceID string
	workloadType     string
}

func (p *AzureBackupProvider) listProtectedItems(ctx context.Context, v vaultRef) ([]protectedItemRef, error) {
	var items []protectedItemRef

	pager := p.protectedItems.NewListPager(v.Name, v.ResourceGroup, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("azure: failed to list protected items in vault %s: %w", v.Name, err)
		}
		for _, item := range page.Value {
			if item == nil || item.ID == nil || item.Properties == nil {
				continue
			}
			base := item.Properties.GetProtectedItem()
			items = append(items, protectedItemRef{
				id:               *item.ID,
				sourceResourceID: safeString(base.SourceResourceID),
				workloadType:     safeString((*string)(base.WorkloadType)),
			})
		}
	}

	return items, nil
}

// mapJobStatus translates Azure job statuses into the state vocabulary the
// rest of the app (and the frontend) already understands from AWS Backup.
func mapJobStatus(status string) string {
	switch strings.ToLower(status) {
	case "completed":
		return "COMPLETED"
	case "completedwithwarnings":
		return "COMPLETED_WITH_WARNINGS"
	case "inprogress":
		return "RUNNING"
	case "failed":
		return "FAILED"
	case "cancelled", "cancelling":
		return "ABORTED"
	case "":
		return "UNKNOWN"
	default:
		return strings.ToUpper(status)
	}
}

// describeSchedule renders an Azure schedule policy as a human-readable
// string. Azure has no cron expression, so this fills the same UI slot.
func describeSchedule(sp backup.SchedulePolicyClassification) string {
	switch s := sp.(type) {
	case *backup.SimpleSchedulePolicy:
		freq := safeString((*string)(s.ScheduleRunFrequency))
		if s.HourlySchedule != nil && s.HourlySchedule.Interval != nil {
			return fmt.Sprintf("Hourly (every %d h)", *s.HourlySchedule.Interval)
		}
		if strings.EqualFold(freq, "Weekly") && len(s.ScheduleRunDays) > 0 {
			days := make([]string, 0, len(s.ScheduleRunDays))
			for _, d := range s.ScheduleRunDays {
				if d != nil {
					days = append(days, string(*d))
				}
			}
			return fmt.Sprintf("Weekly on %s%s", strings.Join(days, ", "), formatRunTimes(s.ScheduleRunTimes))
		}
		if freq != "" {
			return freq + formatRunTimes(s.ScheduleRunTimes)
		}
	case *backup.SimpleSchedulePolicyV2:
		freq := safeString((*string)(s.ScheduleRunFrequency))
		if s.HourlySchedule != nil && s.HourlySchedule.Interval != nil {
			return fmt.Sprintf("Hourly (every %d h)", *s.HourlySchedule.Interval)
		}
		if s.DailySchedule != nil {
			return "Daily" + formatRunTimes(s.DailySchedule.ScheduleRunTimes)
		}
		if s.WeeklySchedule != nil && len(s.WeeklySchedule.ScheduleRunDays) > 0 {
			days := make([]string, 0, len(s.WeeklySchedule.ScheduleRunDays))
			for _, d := range s.WeeklySchedule.ScheduleRunDays {
				if d != nil {
					days = append(days, string(*d))
				}
			}
			return fmt.Sprintf("Weekly on %s%s", strings.Join(days, ", "), formatRunTimes(s.WeeklySchedule.ScheduleRunTimes))
		}
		if freq != "" {
			return freq
		}
	}
	return ""
}

func formatRunTimes(times []*time.Time) string {
	for _, t := range times {
		if t != nil {
			return " at " + t.UTC().Format("15:04") + " UTC"
		}
	}
	return ""
}

// retentionDays reduces an Azure retention policy to a single "delete after N
// days" figure, using the longest configured retention so the number shown
// reflects how long data actually survives.
func retentionDays(rp backup.RetentionPolicyClassification) int64 {
	switch r := rp.(type) {
	case *backup.SimpleRetentionPolicy:
		return durationToDays(r.RetentionDuration)
	case *backup.LongTermRetentionPolicy:
		var longest int64
		if r.DailySchedule != nil {
			longest = maxInt64(longest, durationToDays(r.DailySchedule.RetentionDuration))
		}
		if r.WeeklySchedule != nil {
			longest = maxInt64(longest, durationToDays(r.WeeklySchedule.RetentionDuration))
		}
		if r.MonthlySchedule != nil {
			longest = maxInt64(longest, durationToDays(r.MonthlySchedule.RetentionDuration))
		}
		if r.YearlySchedule != nil {
			longest = maxInt64(longest, durationToDays(r.YearlySchedule.RetentionDuration))
		}
		return longest
	}
	return 0
}

// durationToDays normalises Azure's count + unit retention duration into days.
func durationToDays(d *backup.RetentionDuration) int64 {
	if d == nil || d.Count == nil {
		return 0
	}
	count := int64(*d.Count)
	switch strings.ToLower(safeString((*string)(d.DurationType))) {
	case "days":
		return count
	case "weeks":
		return count * 7
	case "months":
		return count * 30
	case "years":
		return count * 365
	}
	return 0
}

// recoveryPointTime extracts the creation timestamp from whichever concrete
// recovery point type Azure returned.
func recoveryPointTime(rp backup.RecoveryPointClassification) time.Time {
	switch r := rp.(type) {
	case *backup.IaasVMRecoveryPoint:
		if r.RecoveryPointTime != nil {
			return *r.RecoveryPointTime
		}
	case *backup.AzureFileShareRecoveryPoint:
		if r.RecoveryPointTime != nil {
			return *r.RecoveryPointTime
		}
	case *backup.GenericRecoveryPoint:
		if r.RecoveryPointTime != nil {
			return *r.RecoveryPointTime
		}
	case *backup.AzureWorkloadRecoveryPoint:
		if r.RecoveryPointTimeInUTC != nil {
			return *r.RecoveryPointTimeInUTC
		}
	case *backup.AzureWorkloadSQLRecoveryPoint:
		if r.RecoveryPointTimeInUTC != nil {
			return *r.RecoveryPointTimeInUTC
		}
	case *backup.AzureWorkloadSAPHanaRecoveryPoint:
		if r.RecoveryPointTimeInUTC != nil {
			return *r.RecoveryPointTimeInUTC
		}
	}
	return time.Time{}
}

// recoveryPointStatus reports soft-deleted points distinctly so the UI can
// flag data that is pending permanent deletion.
func recoveryPointStatus(rp backup.RecoveryPointClassification) string {
	var props *backup.RecoveryPointProperties
	switch r := rp.(type) {
	case *backup.IaasVMRecoveryPoint:
		props = r.RecoveryPointProperties
	case *backup.AzureFileShareRecoveryPoint:
		props = r.RecoveryPointProperties
	case *backup.GenericRecoveryPoint:
		props = r.RecoveryPointProperties
	case *backup.AzureWorkloadRecoveryPoint:
		props = r.RecoveryPointProperties
	case *backup.AzureWorkloadSQLRecoveryPoint:
		props = r.RecoveryPointProperties
	case *backup.AzureWorkloadSAPHanaRecoveryPoint:
		props = r.RecoveryPointProperties
	}
	if props != nil && props.IsSoftDeleted != nil && *props.IsSoftDeleted {
		return "DELETING"
	}
	return "COMPLETED"
}

// resourceGroupFromID pulls the resource group out of an ARM resource ID of
// the form /subscriptions/{sub}/resourceGroups/{rg}/providers/...
func resourceGroupFromID(id string) string {
	parts := strings.Split(strings.Trim(id, "/"), "/")
	for i := 0; i < len(parts)-1; i++ {
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1]
		}
	}
	return ""
}

// parseProtectedItemID extracts the fabric, protection container and
// protected item names from a protected item ARM ID, all three of which are
// required to enumerate its recovery points.
func parseProtectedItemID(id string) (fabric, container, protectedItem string) {
	parts := strings.Split(strings.Trim(id, "/"), "/")
	for i := 0; i < len(parts)-1; i++ {
		switch strings.ToLower(parts[i]) {
		case "backupfabrics":
			fabric = parts[i+1]
		case "protectioncontainers":
			container = parts[i+1]
		case "protecteditems":
			protectedItem = parts[i+1]
		}
	}
	return fabric, container, protectedItem
}

// extendedPropertyMessage surfaces an error/status message from a job's
// extended property bag when Azure provides one.
func extendedPropertyMessage(bag map[string]*string) string {
	for _, key := range []string{"Error Message", "ErrorMessage", "Job Status", "Policy Name"} {
		if v, ok := bag[key]; ok && v != nil && *v != "" {
			return *v
		}
	}
	return ""
}

// normalizeRegion converts an Azure location to its canonical lowercase,
// space-free form ("UK South" and "uksouth" are the same region).
func normalizeRegion(r string) string {
	return strings.ToLower(strings.ReplaceAll(r, " ", ""))
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func safeString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
