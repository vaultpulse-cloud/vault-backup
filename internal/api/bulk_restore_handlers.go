package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/gorm"
)

func (s *Server) bulkRestoreMember(w http.ResponseWriter, r *http.Request, manage bool) (*models.OrgMember, bool) {
	member, err := s.findMembership(auth.GetUserFromContext(r.Context()).ID)
	if err != nil {
		jsonError(w, http.StatusForbidden, "You do not belong to a workspace")
		return nil, false
	}
	if manage && !member.Role.CanManageCloudAccounts() {
		jsonError(w, http.StatusForbidden, "Your workspace role cannot restore repositories")
		return nil, false
	}
	return member, true
}

func (s *Server) ListBulkRestoreCandidates(w http.ResponseWriter, r *http.Request) {
	member, ok := s.bulkRestoreMember(w, r, true)
	if !ok {
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	candidates, err := service.BulkRestoreCandidates(member.OrgID)
	if err != nil {
		log.Printf("Could not list bulk restore candidates: %v", err)
		jsonError(w, http.StatusInternalServerError, "Could not load backed-up repositories")
		return
	}
	jsonResponse(w, http.StatusOK, candidates)
}

func (s *Server) EnqueueBulkRestore(w http.ResponseWriter, r *http.Request) {
	member, ok := s.bulkRestoreMember(w, r, true)
	if !ok {
		return
	}
	input := githubbackup.BulkRestoreInput{Suffix: "-restored"}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid bulk restore request")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		jsonError(w, http.StatusBadRequest, "Bulk restore request must contain one JSON object")
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	batch, err := service.EnqueueBulkRestore(member.OrgID, input)
	if err != nil {
		switch {
		case errors.Is(err, githubbackup.ErrBulkRequest):
			jsonError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, githubbackup.ErrBulkConflict):
			jsonError(w, http.StatusConflict, err.Error())
		case errors.Is(err, githubbackup.ErrPlanLimit):
			jsonError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, gorm.ErrRecordNotFound):
			jsonError(w, http.StatusNotFound, "Selected repositories, usable snapshots or destination were not found in this workspace")
		default:
			log.Printf("Could not enqueue bulk restore: %v", err)
			jsonError(w, http.StatusInternalServerError, "Could not queue bulk restore")
		}
		return
	}
	jsonResponse(w, http.StatusAccepted, batch)
}

func (s *Server) ListBulkRestoreBatches(w http.ResponseWriter, r *http.Request) {
	member, ok := s.bulkRestoreMember(w, r, false)
	if !ok {
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	batches, err := service.ListBulkRestoreBatches(member.OrgID)
	if err != nil {
		log.Printf("Could not list bulk restores: %v", err)
		jsonError(w, http.StatusInternalServerError, "Could not load bulk restore history")
		return
	}
	jsonResponse(w, http.StatusOK, batches)
}

func (s *Server) GetBulkRestoreBatch(w http.ResponseWriter, r *http.Request) {
	member, ok := s.bulkRestoreMember(w, r, false)
	if !ok {
		return
	}
	service := githubbackup.New(s.db, s.cfg.GitHubAppID, s.cfg.GitHubAppPrivateKey)
	batch, err := service.BulkRestoreBatch(member.OrgID, chi.URLParam(r, "batchID"))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(w, http.StatusNotFound, "Bulk restore not found")
			return
		}
		log.Printf("Could not load bulk restore: %v", err)
		jsonError(w, http.StatusInternalServerError, "Could not load bulk restore")
		return
	}
	jsonResponse(w, http.StatusOK, batch)
}
