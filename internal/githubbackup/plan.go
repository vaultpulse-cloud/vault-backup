package githubbackup

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Unlimited marks a plan limit with no cap.
const Unlimited = -1

// PlanLimits caps GitHub accounts and repositories per Vault Backup workspace.
type PlanLimits struct {
	Tier          string `json:"tier"`
	Accounts      int    `json:"account_limit"`
	Organizations int    `json:"organization_limit"`
	Personal      int    `json:"personal_limit"`
	Repositories  int    `json:"repository_limit"`
}

// PlanUsage reports active connections and selected available repositories.
type PlanUsage struct {
	PlanLimits
	OrganizationsUsed  int `json:"organizations_used"`
	PersonalUsed       int `json:"personal_used"`
	Paused             int `json:"paused"`
	RepositoriesUsed   int `json:"repositories_used"`
	RepositoriesPaused int `json:"repositories_paused"`
}

var ErrPlanLimit = errors.New("this GitHub account is not available")
var ErrRepositoryLimit = errors.New("this repository is not selected or is unavailable")

// LimitsForTier retains the existing API shape while making all installations
// and repositories available without subscription quotas.
func LimitsForTier() PlanLimits {
	return PlanLimits{Tier: "self-hosted", Accounts: Unlimited, Organizations: Unlimited, Personal: Unlimited, Repositories: Unlimited}
}

// effectiveLimits applies the unrestricted self-hosted allowance.
func effectiveLimits(_ *models.Organization) PlanLimits {
	return LimitsForTier()
}

// IsPersonalAccount reports whether a GitHub installation belongs to a user
// rather than an organization.
func IsPersonalAccount(accountType string) bool {
	return strings.EqualFold(accountType, "User")
}

// entitle walks active installations oldest-first and fills the plan's
// allowance; anything left over is paused.
func entitle(limits PlanLimits, installations []models.GitHubInstallation) (map[string]bool, PlanUsage) {
	entitled := map[string]bool{}
	usage := PlanUsage{PlanLimits: limits}
	for _, installation := range installations {
		if installation.Status != "active" {
			continue
		}
		used, limit := &usage.OrganizationsUsed, limits.Organizations
		if IsPersonalAccount(installation.AccountType) {
			used, limit = &usage.PersonalUsed, limits.Personal
		}
		if (limit != Unlimited && *used >= limit) ||
			(limits.Accounts != Unlimited && len(entitled) >= limits.Accounts) {
			usage.Paused++
			continue
		}
		*used++
		entitled[installation.ID] = true
	}
	return entitled, usage
}

func loadActiveInstallations(db *gorm.DB, query string, args ...any) ([]models.GitHubInstallation, error) {
	var installations []models.GitHubInstallation
	err := db.Where("status = ?", "active").Where(query, args...).
		Order("created_at ASC, id ASC").Find(&installations).Error
	return installations, err
}

// OrgPlan returns which of an organization's GitHub connections are within the
// plan allowance, along with plan usage.
func OrgPlan(db *gorm.DB, orgID string) (map[string]bool, PlanUsage, error) {
	limits := LimitsForTier()
	var org models.Organization
	err := db.Where("id = ?", orgID).First(&org).Error
	switch {
	case err == nil:
		limits = effectiveLimits(&org)
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, PlanUsage{}, fmt.Errorf("load organization: %w", err)
	}
	installations, err := loadActiveInstallations(db, "org_id = ?", orgID)
	if err != nil {
		return nil, PlanUsage{}, err
	}
	entitled, usage := entitle(limits, installations)
	repositories, err := selectedRepositories(db, orgID)
	if err != nil {
		return nil, PlanUsage{}, err
	}
	usage.RepositoriesUsed = len(repositories)
	allowed := entitleRepositories(limits, entitled, repositories)
	usage.RepositoriesPaused = len(repositories) - len(allowed)
	return entitled, usage, nil
}

func selectedRepositories(db *gorm.DB, orgID string) ([]models.GitHubRepository, error) {
	var repositories []models.GitHubRepository
	err := db.Joins("JOIN git_hub_installations ON git_hub_installations.id = git_hub_repositories.installation_id").
		Where("git_hub_installations.org_id = ? AND git_hub_repositories.backup_enabled = ? AND git_hub_repositories.available = ?", orgID, true, true).
		Order("git_hub_repositories.created_at ASC, git_hub_repositories.id ASC").Find(&repositories).Error
	return repositories, err
}

func entitleRepositories(limits PlanLimits, installations map[string]bool, repositories []models.GitHubRepository) map[string]bool {
	allowed := map[string]bool{}
	for _, repository := range repositories {
		if installations[repository.InstallationID] && (limits.Repositories == Unlimited || len(allowed) < limits.Repositories) {
			allowed[repository.ID] = true
		}
	}
	return allowed
}

func RepositoryPlan(db *gorm.DB, orgID string) (map[string]bool, error) {
	installations, usage, err := OrgPlan(db, orgID)
	if err != nil {
		return nil, err
	}
	repositories, err := selectedRepositories(db, orgID)
	if err != nil {
		return nil, err
	}
	return entitleRepositories(usage.PlanLimits, installations, repositories), nil
}

func RequireRepositoryEntitled(db *gorm.DB, orgID, repositoryID string) error {
	allowed, err := RepositoryPlan(db, orgID)
	if err != nil {
		return err
	}
	if !allowed[repositoryID] {
		return ErrRepositoryLimit
	}
	return nil
}

// ValidateRepositorySelection serializes workspace-wide selection changes.
// The caller must run it in the same transaction as the selection update.
func ValidateRepositorySelection(db *gorm.DB, orgID, installationID string, selected int) error {
	var org models.Organization
	if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).First(&org, "id = ?", orgID).Error; err != nil {
		return err
	}
	repositories, err := selectedRepositories(db, orgID)
	if err != nil {
		return err
	}
	other := 0
	current := 0
	for _, repository := range repositories {
		if repository.InstallationID == installationID {
			current++
		} else {
			other++
		}
	}
	limit := effectiveLimits(&org).Repositories
	if limit != Unlimited && other+selected > limit && selected > current {
		return fmt.Errorf("%w: this plan allows %d repositories across your workspace (%d selected on other connections)", ErrRepositoryLimit, limit, other)
	}
	return nil
}

// RequireEntitled returns ErrPlanLimit when an active installation is over the
// organization's plan allowance.
func RequireEntitled(db *gorm.DB, installation *models.GitHubInstallation) error {
	if installation.Status != "active" {
		// Suspended or removed connections are reported by their own status checks.
		return nil
	}
	entitled, _, err := OrgPlan(db, installation.OrgID)
	if err != nil {
		return err
	}
	if !entitled[installation.ID] {
		return ErrPlanLimit
	}
	return nil
}

// entitledRepositoryIDs lists selected repositories within both plan allowances.
func entitledRepositoryIDs(db *gorm.DB) ([]string, error) {
	installations, err := loadActiveInstallations(db, "1 = 1")
	if err != nil {
		return nil, err
	}
	byOrg := map[string][]models.GitHubInstallation{}
	orgIDs := []string{}
	for _, installation := range installations {
		if _, seen := byOrg[installation.OrgID]; !seen {
			orgIDs = append(orgIDs, installation.OrgID)
		}
		byOrg[installation.OrgID] = append(byOrg[installation.OrgID], installation)
	}
	if len(orgIDs) == 0 {
		return []string{}, nil
	}
	var orgs []models.Organization
	if err := db.Where("id IN ?", orgIDs).Find(&orgs).Error; err != nil {
		return nil, err
	}
	ids := []string{}
	for i := range orgs {
		entitled, _ := entitle(effectiveLimits(&orgs[i]), byOrg[orgs[i].ID])
		repositories, err := selectedRepositories(db, orgs[i].ID)
		if err != nil {
			return nil, err
		}
		for id := range entitleRepositories(effectiveLimits(&orgs[i]), entitled, repositories) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
