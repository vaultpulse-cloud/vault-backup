package githubbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const MaxBulkRestoreRepositories = 100

var ErrBulkRequest = errors.New("invalid bulk restore request")
var ErrBulkConflict = errors.New("bulk restore request conflicts with an existing batch")

type BulkRestoreInput struct {
	RequestID            string   `json:"request_id"`
	RepositoryIDs        []string `json:"repository_ids"`
	TargetInstallationID string   `json:"target_installation_id"`
	Prefix               string   `json:"prefix"`
	Suffix               string   `json:"suffix"`
}

type BulkRestoreCandidate struct {
	RepositoryID      string    `json:"repository_id"`
	InstallationID    string    `json:"installation_id"`
	FullName          string    `json:"full_name"`
	BackupRunID       string    `json:"backup_run_id"`
	SnapshotAt        time.Time `json:"snapshot_at"`
	CanRestore        bool      `json:"can_restore"`
	UnavailableReason string    `json:"unavailable_reason,omitempty"`
}

type BulkRestoreBatch struct {
	ID        string                    `json:"id"`
	CreatedAt time.Time                 `json:"created_at"`
	Items     []models.GitHubRestoreRun `json:"items"`
}

func (s *Service) BulkRestoreCandidates(orgID string) ([]BulkRestoreCandidate, error) {
	candidates := []BulkRestoreCandidate{}
	err := s.db.Table("git_hub_repositories r").
		Select("DISTINCT ON (r.id) r.id AS repository_id, r.installation_id, r.full_name, b.id AS backup_run_id, COALESCE(b.completed_at, b.created_at) AS snapshot_at").
		Joins("JOIN git_hub_installations i ON i.id = r.installation_id").
		Joins("JOIN git_hub_backup_runs b ON b.repository_id = r.id").
		Where("i.org_id = ? AND b.status = ? AND b.s3_key <> ''", orgID, "completed").
		Order("r.id, COALESCE(b.completed_at, b.created_at) DESC, b.created_at DESC, b.id DESC").Scan(&candidates).Error
	if err != nil {
		return nil, err
	}
	entitled, _, err := OrgPlan(s.db, orgID)
	if err != nil {
		return nil, err
	}
	var installations []models.GitHubInstallation
	if err := s.db.Where("org_id = ?", orgID).Find(&installations).Error; err != nil {
		return nil, err
	}
	active := map[string]bool{}
	for _, installation := range installations {
		active[installation.ID] = installation.Status == "active" && entitled[installation.ID]
	}
	var destinations []models.GitHubStorageDestination
	if err := s.db.Where("org_id = ?", orgID).Find(&destinations).Error; err != nil {
		return nil, err
	}
	configured := map[string]bool{}
	for _, destination := range destinations {
		configured[destination.InstallationID] = DestinationResponse(&destination).Configured
	}
	for i := range candidates {
		item := &candidates[i]
		switch {
		case !active[item.InstallationID]:
			item.UnavailableReason = "Source connection is inactive"
		case !configured[item.InstallationID]:
			item.UnavailableReason = "Source archive storage is not configured"
		default:
			item.CanRestore = true
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].FullName < candidates[j].FullName })
	return candidates, nil
}

func (s *Service) BulkRestoreBatch(orgID, batchID string) (*BulkRestoreBatch, error) {
	items := []models.GitHubRestoreRun{}
	if err := s.db.Where("bulk_org_id = ? AND bulk_batch_id = ?", orgID, batchID).
		Order("bulk_source_full_name ASC, id ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	return &BulkRestoreBatch{ID: batchID, CreatedAt: items[0].CreatedAt, Items: items}, nil
}

func (s *Service) ListBulkRestoreBatches(orgID string) ([]BulkRestoreBatch, error) {
	var ids []string
	if err := s.db.Model(&models.GitHubRestoreRun{}).Where("bulk_org_id = ? AND bulk_batch_id <> ''", orgID).
		Group("bulk_batch_id").Order("MAX(created_at) DESC").Limit(20).Pluck("bulk_batch_id", &ids).Error; err != nil {
		return nil, err
	}
	batches := []BulkRestoreBatch{}
	for _, id := range ids {
		batch, err := s.BulkRestoreBatch(orgID, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		batches = append(batches, *batch)
	}
	return batches, nil
}

func (s *Service) EnqueueBulkRestore(orgID string, input BulkRestoreInput) (*BulkRestoreBatch, error) {
	if id, err := uuid.Parse(input.RequestID); err != nil || id.String() != input.RequestID {
		return nil, fmt.Errorf("%w: request_id must be a canonical UUID", ErrBulkRequest)
	}
	if len(input.RepositoryIDs) == 0 || len(input.RepositoryIDs) > MaxBulkRestoreRepositories {
		return nil, fmt.Errorf("%w: select between 1 and %d repositories", ErrBulkRequest, MaxBulkRestoreRepositories)
	}
	if len(input.Prefix) > 100 || len(input.Suffix) > 100 {
		return nil, fmt.Errorf("%w: prefix and suffix must each be at most 100 characters", ErrBulkRequest)
	}
	input.RepositoryIDs = append([]string(nil), input.RepositoryIDs...)
	sort.Strings(input.RepositoryIDs)
	for i, id := range input.RepositoryIDs {
		if id == "" || (i > 0 && id == input.RepositoryIDs[i-1]) {
			return nil, fmt.Errorf("%w: repository IDs must be nonempty and unique", ErrBulkRequest)
		}
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(data)
	requestHash := hex.EncodeToString(hash[:])
	err = s.db.Transaction(func(tx *gorm.DB) error {
		var org models.Organization
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&org, "id = ?", orgID).Error; err != nil {
			return err
		}
		service := New(tx, s.appID, s.appPrivateKey)
		existing, err := service.BulkRestoreBatch(orgID, input.RequestID)
		if err == nil {
			if existing.Items[0].BulkRequestHash != requestHash {
				return ErrBulkConflict
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var locked []models.GitHubInstallation
		if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("org_id = ?", orgID).Order("id").Find(&locked).Error; err != nil {
			return err
		}
		var target models.GitHubInstallation
		if err := tx.First(&target, "id = ? AND org_id = ?", input.TargetInstallationID, orgID).Error; err != nil {
			return err
		}
		if target.AccountType != "Organization" {
			return fmt.Errorf("%w: destination must be a GitHub organization", ErrBulkRequest)
		}
		if target.Status != "active" {
			return fmt.Errorf("%w: destination connection is not active", ErrBulkRequest)
		}
		if err := RequireEntitled(tx, &target); err != nil {
			return err
		}
		candidates, err := service.BulkRestoreCandidates(orgID)
		if err != nil {
			return err
		}
		byID := map[string]BulkRestoreCandidate{}
		for _, candidate := range candidates {
			byID[candidate.RepositoryID] = candidate
		}
		names := map[string]bool{}
		runs := make([]models.GitHubRestoreRun, 0, len(input.RepositoryIDs))
		for _, id := range input.RepositoryIDs {
			candidate, ok := byID[id]
			if !ok {
				return gorm.ErrRecordNotFound
			}
			if !candidate.CanRestore {
				return fmt.Errorf("%w: %s: %s", ErrBulkRequest, candidate.FullName, candidate.UnavailableReason)
			}
			_, originalName, _ := strings.Cut(candidate.FullName, "/")
			name := input.Prefix + originalName + input.Suffix
			if !validRepositoryName(target.AccountLogin+"/"+name) || len(name) > 100 || strings.HasSuffix(strings.ToLower(name), ".git") {
				return fmt.Errorf("%w: invalid destination name for %s (maximum 100 characters)", ErrBulkRequest, candidate.FullName)
			}
			if names[strings.ToLower(name)] {
				return fmt.Errorf("%w: selected repositories map to the same destination name %q; restore them in separate batches with different prefixes", ErrBulkRequest, name)
			}
			names[strings.ToLower(name)] = true
			var active int64
			if err := tx.Model(&models.GitHubRestoreRun{}).
				Where("bulk_org_id = ? AND bulk_target_installation_id = ? AND LOWER(bulk_target_full_name) = ? AND status IN ?",
					orgID, target.ID, strings.ToLower(target.AccountLogin+"/"+name), []string{"pending", "running"}).
				Count(&active).Error; err != nil {
				return err
			}
			if active > 0 {
				return fmt.Errorf("%w: %s already has a pending or running bulk restore", ErrBulkConflict, name)
			}
			runs = append(runs, models.GitHubRestoreRun{
				ID: uuid.NewString(), BackupRunID: candidate.BackupRunID, Status: "pending",
				BulkBatchID: input.RequestID, BulkOrgID: orgID, BulkRequestHash: requestHash,
				BulkSourceInstallationID: candidate.InstallationID, BulkTargetInstallationID: target.ID,
				BulkSourceFullName: candidate.FullName, BulkTargetFullName: target.AccountLogin + "/" + name,
			})
		}
		return tx.Create(&runs).Error
	})
	if err != nil {
		return nil, err
	}
	return s.BulkRestoreBatch(orgID, input.RequestID)
}

func (s *Service) prepareBulkRestore(ctx context.Context, run *models.GitHubRestoreRun) error {
	if run.BulkBatchID == "" || run.TargetRepositoryID != "" {
		return nil
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		// Match connection-removal locking. Its busy check also sees pending
		// bulk jobs, including destinations that do not have repositories yet.
		ids := []string{run.BulkSourceInstallationID, run.BulkTargetInstallationID}
		sort.Strings(ids)
		for i, id := range ids {
			if i > 0 && id == ids[i-1] {
				continue
			}
			if err := lockStorageInstallation(tx, run.BulkOrgID, id); err != nil {
				return err
			}
		}
		service := New(tx, s.appID, s.appPrivateKey)
		_, target, err := service.restoreInstallations(run.BulkOrgID, run.BulkSourceInstallationID, run.BulkTargetInstallationID)
		if err != nil {
			return err
		}
		if target.AccountType != "Organization" {
			return fmt.Errorf("bulk restore destination must remain a GitHub organization")
		}
		name := strings.TrimPrefix(run.BulkTargetFullName, target.AccountLogin+"/")
		if name == run.BulkTargetFullName {
			return fmt.Errorf("destination account changed; review the requested target before retrying")
		}
		repository, err := service.CreateRestoreTarget(ctx, run.BulkOrgID, run.BulkSourceInstallationID, run.BackupRunID, name, true, run.BulkTargetInstallationID)
		if err != nil {
			return err
		}
		if err := tx.Model(run).Update("target_repository_id", repository.ID).Error; err != nil {
			return err
		}
		run.TargetRepositoryID = repository.ID
		return nil
	})
}
