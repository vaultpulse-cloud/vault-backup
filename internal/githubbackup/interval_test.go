package githubbackup

import (
	"testing"
	"time"
)

func TestBackupIntervals(t *testing.T) {
	for input, want := range map[string]time.Duration{"1d": 24 * time.Hour, "24h": 24 * time.Hour, "1m": time.Minute, "2d": 48 * time.Hour} {
		got, err := ParseBackupInterval(input)
		if err != nil || got != want {
			t.Fatalf("%s: got %v, %v", input, got, err)
		}

	}

	for _, input := range []string{"", "0m", "-1h", "1s", "1.5h", "1h30m", " 1d", "1M", "999999999999999999999d"} {
		if _, err := ParseBackupInterval(input); err == nil {
			t.Errorf("accepted invalid interval %q", input)
		}
	}
	for _, tc := range []struct {
		workspace, override string
		want                time.Duration
	}{
		{"1d", "", 24 * time.Hour},
		{"1d", "1m", time.Minute},
	} {
		got, err := EffectiveBackupInterval(tc.workspace, tc.override)
		if err != nil || got != tc.want {
			t.Fatalf("effective interval: %v, %v", got, err)
		}
	}
}

func TestIntervalAwareHealth(t *testing.T) {
	now := time.Now()
	last := now.Add(-30 * time.Hour)
	repo := OverviewRepository{LastSuccessAt: &last, backupInterval: 48 * time.Hour}
	if got := repositoryHealth(repo, nil, true, now); got != HealthHealthy {
		t.Fatalf("two-day interval incorrectly marked stale: %s", got)
	}
	repo.backupInterval = time.Hour
	if got := repositoryHealth(repo, nil, true, now); got != HealthStale {
		t.Fatalf("missed hourly interval not marked stale: %s", got)
	}
}
