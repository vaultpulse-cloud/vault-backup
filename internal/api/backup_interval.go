package api

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Server) GetBackupInterval(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}
	var org models.Organization
	if err := s.db.First(&org, "id = ?", member.OrgID).Error; err != nil {
		log.Printf("load workspace backup interval: %v", err)
		jsonError(w, http.StatusInternalServerError, "Could not load backup interval")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"backup_interval": org.BackupInterval})
}

func (s *Server) SetBackupInterval(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	member, err := s.findMembership(user.ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to an organization yet")
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub backups")
		return
	}
	s.saveBackupInterval(w, r, member.OrgID, "")
}

func (s *Server) SetRepositoryBackupInterval(w http.ResponseWriter, r *http.Request) {
	installation, member, ok := s.findGitHubInstallation(w, r)
	if !ok {
		return
	}
	if !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your organization role cannot manage GitHub backups")
		return
	}
	var repo models.GitHubRepository
	if err := s.db.First(&repo, "id = ? AND installation_id = ?", chi.URLParam(r, "repositoryID"), installation.ID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(w, http.StatusNotFound, "Repository not found")
		} else {
			log.Printf("load repository backup interval: %v", err)
			jsonError(w, http.StatusInternalServerError, "Could not load repository")
		}
		return
	}
	s.saveBackupInterval(w, r, member.OrgID, repo.ID)
}

func (s *Server) saveBackupInterval(w http.ResponseWriter, r *http.Request, orgID, repoID string) {
	var request struct {
		Interval *string `json:"backup_interval"`
	}
	if !decodeAdminRequest(w, r, &request) {
		return
	}
	if request.Interval == nil {
		jsonError(w, http.StatusBadRequest, "backup_interval is required")
		return
	}
	value := *request.Interval
	if repoID == "" || value != "" {
		if _, err := githubbackup.ParseBackupInterval(value); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var org models.Organization
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&org, "id = ?", orgID).Error; err != nil {
			return err
		}
		if repoID == "" {
			if org.BackupInterval == value {
				return nil
			}
			interval, err := githubbackup.ParseBackupInterval(value)
			if err != nil {
				return err
			}
			if err := tx.Model(&org).Update("backup_interval", value).Error; err != nil {
				return err
			}
			return tx.Model(&models.GitHubRepository{}).
				Where("installation_id IN (?) AND backup_interval = ? AND backup_enabled = ?",
					tx.Model(&models.GitHubInstallation{}).Select("id").Where("org_id = ?", orgID), "", true).
				Update("next_backup_at", time.Now().UTC().Add(interval)).Error
		}
		interval, err := githubbackup.EffectiveBackupInterval(org.BackupInterval, value)
		if err != nil {
			return err
		}
		var repo models.GitHubRepository
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&repo, "id = ? AND installation_id IN (?)", repoID,
			tx.Model(&models.GitHubInstallation{}).Select("id").Where("org_id = ?", orgID)).Error; err != nil {
			return err
		}
		if repo.BackupInterval == value {
			return nil
		}
		updates := map[string]any{"backup_interval": value}
		if repo.BackupEnabled {
			updates["next_backup_at"] = time.Now().UTC().Add(interval)
		}
		return tx.Model(&repo).Updates(updates).Error
	})
	if err != nil {
		log.Printf("save backup interval: %v", err)
		jsonError(w, http.StatusInternalServerError, "Could not save backup interval")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"backup_interval": value})
}
