package githubbackup

import (
	"fmt"
	"testing"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
)

func TestSelfHostedHasNoSubscriptionLimits(t *testing.T) {
	for _, tier := range []string{"self-hosted"} {
		limits := LimitsForTier()
		installations := []models.GitHubInstallation{
			{ID: "user", AccountType: "User", Status: "active"},
			{ID: "org1", AccountType: "Organization", Status: "active"},
			{ID: "org2", AccountType: "Organization", Status: "active"},
			{ID: "suspended", Status: "suspended"},
		}
		allowed, usage := entitle(limits, installations)
		if len(allowed) != 3 || allowed["suspended"] || usage.Paused != 0 {
			t.Fatalf("%s installations: %v %+v", tier, allowed, usage)
		}
		var repos []models.GitHubRepository
		for i := 0; i < 150; i++ {
			repos = append(repos, models.GitHubRepository{ID: fmt.Sprint(i), InstallationID: "org1"})
		}
		repos = append(repos, models.GitHubRepository{ID: "suspended", InstallationID: "suspended"})
		if selected := entitleRepositories(limits, allowed, repos); len(selected) != 150 || selected["suspended"] {
			t.Fatalf("%s: selected=%v", tier, selected)
		}
	}
}
