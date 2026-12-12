package models

import (
	"time"

	"github.com/kamilczarnecki/cloudbackup/internal/secure"
)

type CloudProvider string

const (
	ProviderAWS   CloudProvider = "aws"
	ProviderAzure CloudProvider = "azure"
	ProviderGCP   CloudProvider = "gcp"
)

type AuthType string

const (
	AuthTypeStaticKey  AuthType = "static_key"
	AuthTypeAssumeRole AuthType = "assume_role"
	AuthTypeOIDC       AuthType = "oidc"
	// AuthTypeServicePrincipal is the Azure equivalent of a static key pair:
	// an Entra ID app registration authenticating with a client secret.
	AuthTypeServicePrincipal AuthType = "service_principal"
	// AuthTypeWorkloadIdentity is the Azure federated-credential (OIDC) flow.
	AuthTypeWorkloadIdentity AuthType = "workload_identity"
)

type OrgRole string

const (
	// RoleOwner: Full control - created the org,
	// can invite/remove any member (including Admins), delete the organization,
	// manage cloud accounts, and view everything. Automatically assigned to the creator.
	RoleOwner OrgRole = "owner"
	// RoleAdmin: Manages team members (invite/remove Maintainers & Viewers) and
	// cloud accounts, and views everything.
	// Cannot remove the Owner or delete the organization.
	RoleAdmin OrgRole = "admin"
	// RoleMaintainer: Can connect/manage cloud accounts and backup plans
	// (operational work), and view everything. Cannot manage members.
	RoleMaintainer OrgRole = "maintainer"
	// RoleViewer: Read-only access to backup plans, jobs, and recovery points.
	// Cannot manage cloud accounts or members.
	RoleViewer OrgRole = "viewer"
)

// CanManageMembers returns true if the role can invite/remove org members
func (r OrgRole) CanManageMembers() bool {
	return r == RoleOwner || r == RoleAdmin
}

// CanManageCloudAccounts returns true if the role can add/remove cloud accounts
func (r OrgRole) CanManageCloudAccounts() bool {
	return r == RoleOwner || r == RoleAdmin || r == RoleMaintainer
}

// CanManageOrgSettings returns true if the role can edit organization
// profile details (name, description, website).
func (r OrgRole) CanManageOrgSettings() bool {
	return r == RoleOwner || r == RoleAdmin
}

// CanAssignRole returns true if the acting role is permitted to assign the
// given target role to another member. Only Owners/Admins can change roles,
// and only the Owner can promote/demote another Admin.
func (r OrgRole) CanAssignRole(target OrgRole) bool {
	if !target.IsValidInviteRole() {
		return false
	}
	if r == RoleOwner {
		return true
	}
	if r == RoleAdmin {
		return target == RoleMaintainer || target == RoleViewer
	}
	return false
}

// IsValidInviteRole returns true if the role can be assigned to an invited member
// (Owner is reserved for the org creator and cannot be granted via invite)
func (r OrgRole) IsValidInviteRole() bool {
	return r == RoleAdmin || r == RoleMaintainer || r == RoleViewer
}

// Organization represents a multi-tenant SaaS workspace
type Organization struct {
	BackupInterval string `gorm:"type:varchar(32);not null;default:'1d'" json:"backup_interval"`
	ID             string `gorm:"primaryKey;type:varchar(64)" json:"id"`
	Name           string `gorm:"type:varchar(255);not null" json:"name"`
	Description    string `gorm:"type:text" json:"description,omitempty"`
	Website        string `gorm:"type:varchar(255)" json:"website,omitempty"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	Members   []OrgMember    `gorm:"foreignKey:OrgID;constraint:OnDelete:CASCADE" json:"members,omitempty"`
	Accounts  []CloudAccount `gorm:"foreignKey:OrgID;constraint:OnDelete:CASCADE" json:"accounts,omitempty"`
}

type User struct {
	ID             string      `gorm:"primaryKey;type:varchar(64)" json:"id"`
	Email          string      `gorm:"uniqueIndex;type:varchar(255);not null" json:"email"`
	PasswordHash   string      `gorm:"type:varchar(255)" json:"-"`
	Name           string      `gorm:"type:varchar(255)" json:"name"`
	AvatarURL      string      `gorm:"type:text" json:"avatar_url"`
	GoogleID       *string     `gorm:"uniqueIndex;type:varchar(128)" json:"google_id,omitempty"`
	GitHubID       *string     `gorm:"uniqueIndex;type:varchar(128)" json:"github_id,omitempty"`
	HasPassword    bool        `gorm:"-" json:"has_password"`
	MFAEnabled     bool        `gorm:"default:false" json:"mfa_enabled"`
	MFASecret      string      `gorm:"type:varchar(255)" json:"-"`
	IsSuperAdmin   bool        `gorm:"default:false" json:"is_super_admin"`
	IsBlocked      bool        `gorm:"default:false;not null" json:"is_blocked"`
	SessionVersion int         `gorm:"default:0;not null" json:"-"`
	CreatedAt      time.Time   `json:"created_at"`
	UpdatedAt      time.Time   `json:"updated_at"`
	Memberships    []OrgMember `gorm:"foreignKey:UserID;constraint:OnDelete:CASCADE" json:"memberships,omitempty"`
}

type MemberStatus string

const (
	MemberStatusActive  MemberStatus = "active"
	MemberStatusPending MemberStatus = "pending"
)

// OrgMember maps users to organizations with role, status and seat tracking
type OrgMember struct {
	ID        string       `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OrgID     string       `gorm:"index;type:varchar(64);not null" json:"org_id"`
	UserID    string       `gorm:"index;type:varchar(64);not null" json:"user_id"`
	Role      OrgRole      `gorm:"type:varchar(32);default:'viewer'" json:"role"`
	Status    MemberStatus `gorm:"type:varchar(32);default:'pending'" json:"status"`
	InvitedAt *time.Time   `json:"invited_at,omitempty"`
	JoinedAt  *time.Time   `json:"joined_at,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
	User      *User        `gorm:"foreignKey:UserID" json:"user,omitempty"`
}

// CloudAccount represents a connected organization or account
type CloudAccount struct {
	ID          string                 `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OrgID       string                 `gorm:"index;type:varchar(64);not null" json:"org_id"`
	UserID      string                 `gorm:"index;type:varchar(64);not null" json:"user_id"`
	Name        string                 `gorm:"type:varchar(255);not null" json:"name"`
	Provider    CloudProvider          `gorm:"type:varchar(32);not null" json:"provider"`
	AuthType    AuthType               `gorm:"type:varchar(32);not null" json:"auth_type"`
	Region      string                 `gorm:"type:varchar(64);not null" json:"region"`
	AccountID   string                 `gorm:"type:varchar(128)" json:"account_id,omitempty"`
	RoleARN     string                 `gorm:"type:varchar(255)" json:"role_arn,omitempty"`    // For AssumeRole / OIDC
	ExternalID  string                 `gorm:"type:varchar(255)" json:"external_id,omitempty"` // Cross-account security
	AccessKeyID secure.EncryptedString `gorm:"type:text" json:"access_key_id,omitempty"`       // Encrypted at rest (see internal/secure)
	SecretKey   secure.EncryptedString `gorm:"type:text" json:"secret_key,omitempty"`          // Encrypted at rest; also scrubbed from every API response
	// Azure-specific. AccessKeyID/SecretKey are reused for the service
	// principal's client ID and client secret so that the existing
	// secret-scrubbing in the API layer also covers Azure credentials.
	TenantID       string    `gorm:"type:varchar(128)" json:"tenant_id,omitempty"`
	SubscriptionID string    `gorm:"type:varchar(128)" json:"subscription_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// GitHubInstallation links a GitHub App installation to one Vault Backup
// organization. Installation tokens are minted just in time and never stored.
type GitHubInstallation struct {
	ID                string    `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OrgID             string    `gorm:"index;type:varchar(64);not null" json:"org_id"`
	InstalledByUserID string    `gorm:"type:varchar(64);not null" json:"installed_by_user_id"`
	InstallationID    int64     `gorm:"uniqueIndex;not null" json:"installation_id"`
	GitHubAccountID   int64     `gorm:"not null" json:"github_account_id"`
	AccountLogin      string    `gorm:"type:varchar(255);not null" json:"account_login"`
	AccountType       string    `gorm:"type:varchar(32);not null" json:"account_type"`
	Status            string    `gorm:"type:varchar(32);not null;default:'active'" json:"status"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// GitHubInstallState is a short-lived, single-use CSRF token for the GitHub
// App installation callback.
type GitHubInstallState struct {
	State     string    `gorm:"primaryKey;type:varchar(128)" json:"-"`
	OrgID     string    `gorm:"index;type:varchar(64);not null" json:"-"`
	UserID    string    `gorm:"type:varchar(64);not null" json:"-"`
	ExpiresAt time.Time `gorm:"index;not null" json:"-"`
	CreatedAt time.Time `json:"-"`
}

// GitHubRepository tracks the repositories visible to one App installation.
// Selection is tenant-scoped and does not grant any additional GitHub access.
type GitHubRepository struct {
	BackupInterval string     `gorm:"type:varchar(32);not null;default:''" json:"backup_interval"`
	ID             string     `gorm:"primaryKey;type:varchar(64)" json:"id"`
	InstallationID string     `gorm:"uniqueIndex:idx_github_install_repo;type:varchar(64);not null" json:"installation_id"`
	GitHubRepoID   int64      `gorm:"uniqueIndex:idx_github_install_repo;not null" json:"github_repo_id"`
	FullName       string     `gorm:"type:varchar(512);not null" json:"full_name"`
	Private        bool       `json:"private"`
	DefaultBranch  string     `gorm:"type:varchar(255)" json:"default_branch"`
	SizeKB         int64      `json:"size_kb"`
	Archived       bool       `json:"archived"`
	Available      bool       `gorm:"default:true;not null" json:"available"`
	BackupEnabled  bool       `gorm:"default:false;not null" json:"backup_enabled"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	NextBackupAt   *time.Time `gorm:"index" json:"next_backup_at,omitempty"`
	LastBackupAt   *time.Time `json:"last_backup_at,omitempty"`
}

type GitHubStorageDestination struct {
	Provider          string                 `gorm:"type:varchar(16);default:'s3'" json:"provider"`
	AzureAccount      string                 `gorm:"type:varchar(24)" json:"azure_account"`
	AzureContainer    string                 `gorm:"type:varchar(63)" json:"azure_container"`
	AzureTenantID     string                 `gorm:"type:varchar(36)" json:"azure_tenant_id"`
	AzureClientID     string                 `gorm:"type:varchar(36)" json:"azure_client_id"`
	AzureClientSecret secure.EncryptedString `gorm:"type:text" json:"-"`
	ID                string                 `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OrgID             string                 `gorm:"index;type:varchar(64);not null" json:"org_id"`
	InstallationID    string                 `gorm:"uniqueIndex;type:varchar(64);not null" json:"installation_id"`
	Bucket            string                 `gorm:"type:varchar(255)" json:"bucket"`
	Region            string                 `gorm:"type:varchar(64)" json:"region"`
	RoleARN           string                 `gorm:"type:varchar(255)" json:"role_arn"`
	AuthType          string                 `gorm:"type:varchar(32);default:'role'" json:"auth_type"`
	AccessKeyID       secure.EncryptedString `gorm:"type:text" json:"-"`
	SecretAccessKey   secure.EncryptedString `gorm:"type:text" json:"-"`
	Prefix            string                 `gorm:"type:varchar(512)" json:"prefix"`
	ExternalID        secure.EncryptedString `gorm:"type:text" json:"-"`
	RetentionDays     int                    `gorm:"not null;default:30" json:"retention_days"`
	LastTestAt        *time.Time             `json:"last_test_at,omitempty"`
	LastTestPassed    *bool                  `json:"last_test_passed,omitempty"`
	CreatedAt         time.Time              `json:"created_at"`
	UpdatedAt         time.Time              `json:"updated_at"`
}

type GitHubBackupRun struct {
	ID           string     `gorm:"primaryKey;type:varchar(64)" json:"id"`
	RepositoryID string     `gorm:"index;uniqueIndex:idx_github_run_schedule;type:varchar(64);not null" json:"repository_id"`
	ScheduledFor time.Time  `gorm:"uniqueIndex:idx_github_run_schedule;not null" json:"scheduled_for"`
	Status       string     `gorm:"type:varchar(32);index;not null" json:"status"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	S3Key        string     `gorm:"type:varchar(1024)" json:"s3_key,omitempty"`
	SizeBytes    int64      `json:"size_bytes"`
	ErrorMessage string     `gorm:"type:text" json:"error_message,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

type GitHubRestoreRun struct {
	BulkBatchID              string     `gorm:"index;type:varchar(64)" json:"bulk_batch_id,omitempty"`
	BulkOrgID                string     `gorm:"index;type:varchar(64)" json:"-"`
	BulkRequestHash          string     `gorm:"type:varchar(64)" json:"-"`
	BulkSourceInstallationID string     `gorm:"type:varchar(64)" json:"-"`
	BulkTargetInstallationID string     `gorm:"index;type:varchar(64)" json:"-"`
	BulkSourceFullName       string     `gorm:"type:varchar(512)" json:"source_full_name,omitempty"`
	BulkTargetFullName       string     `gorm:"type:varchar(512)" json:"bulk_target_full_name,omitempty"`
	ID                       string     `gorm:"primaryKey;type:varchar(64)" json:"id"`
	BackupRunID              string     `gorm:"index;type:varchar(64);not null" json:"backup_run_id"`
	TargetRepositoryID       string     `gorm:"index;type:varchar(64);not null" json:"target_repository_id"`
	Status                   string     `gorm:"type:varchar(32);index;not null" json:"status"`
	StartedAt                *time.Time `json:"started_at,omitempty"`
	CompletedAt              *time.Time `json:"completed_at,omitempty"`
	ErrorMessage             string     `gorm:"type:text" json:"error_message,omitempty"`
	CreatedAt                time.Time  `json:"created_at"`
}

// Report documents are immutable evidence snapshots, not live compliance verdicts.
type GitHubReadinessReport struct {
	ID              string    `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OrgID           string    `gorm:"index:idx_readiness_org_created;type:varchar(64);not null" json:"-"`
	CreatedByUserID string    `gorm:"type:varchar(64);not null" json:"-"`
	WorkspaceName   string    `gorm:"type:varchar(255);not null" json:"workspace_name"`
	RepositoryCount int       `json:"repository_count"`
	Document        string    `gorm:"type:text;not null" json:"-"`
	CreatedAt       time.Time `gorm:"index:idx_readiness_org_created" json:"created_at"`
}

// BackupRuleInfo summarizes a single scheduling rule within a backup plan
type BackupRuleInfo struct {
	RuleName                   string `json:"rule_name"`
	TargetVault                string `json:"target_vault"`
	ScheduleCron               string `json:"schedule_cron,omitempty"`
	StartWindowMinutes         int64  `json:"start_window_minutes,omitempty"`
	CompletionWindowMinutes    int64  `json:"completion_window_minutes,omitempty"`
	MoveToColdStorageAfterDays int64  `json:"move_to_cold_storage_after_days,omitempty"`
	DeleteAfterDays            int64  `json:"delete_after_days,omitempty"`
}

// BackupPlan represents a backup policy/plan
type BackupPlan struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Provider        string           `json:"provider"`
	AccountID       string           `json:"account_id"`
	Region          string           `json:"region"`
	VersionID       string           `json:"version_id,omitempty"`
	RulesCount      int              `json:"rules_count"`
	TargetVault     string           `json:"target_vault,omitempty"`
	ScheduleCron    string           `json:"schedule_cron,omitempty"`
	DeleteAfterDays int64            `json:"delete_after_days,omitempty"`
	Rules           []BackupRuleInfo `json:"rules,omitempty"`
	CreationDate    time.Time        `json:"creation_date"`
}

// BackupJob represents an execution/run of a backup
type BackupJob struct {
	ID                string     `json:"id"`
	AccountID         string     `json:"account_id"`
	BackupPlanID      string     `json:"backup_plan_id,omitempty"`
	BackupVaultName   string     `json:"backup_vault_name"`
	ResourceArn       string     `json:"resource_arn"`
	ResourceType      string     `json:"resource_type"`
	State             string     `json:"state"` // COMPLETED, RUNNING, FAILED, ABORTED
	PercentDone       string     `json:"percent_done"`
	BackupSizeInBytes *int64     `json:"backup_size_bytes,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	CompletionDate    *time.Time `json:"completion_date,omitempty"`
	StatusMessage     string     `json:"status_message,omitempty"`
}

// RecoveryPoint represents a created snapshot/backup
type RecoveryPoint struct {
	RecoveryPointArn  string    `json:"recovery_point_arn"`
	BackupVaultName   string    `json:"backup_vault_name"`
	ResourceArn       string    `json:"resource_arn"`
	ResourceType      string    `json:"resource_type"`
	Status            string    `json:"status"`
	CreationDate      time.Time `json:"creation_date"`
	BackupSizeInBytes *int64    `json:"backup_size_bytes,omitempty"`
}
