package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
)

func NewRouter(server *Server) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(originVerifyMiddleware(server.cfg.OriginVerifySecret))
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
		AllowCredentials: true,
		MaxAge:           300,
	}))

	// API Routes
	r.Route("/api/v1", func(r chi.Router) {
		// Public Auth Routes
		r.Route("/auth", func(r chi.Router) {
			r.Post("/register", server.Register)
			r.Post("/login", server.Login)
			r.Get("/google/login", server.GoogleLogin)
			r.Get("/google/callback", server.GoogleCallback)
			r.Get("/github/login", server.GitHubLogin)
			r.Get("/github/callback", server.GitHubLoginCallback)
			r.Post("/github/mfa", server.GitHubLoginMFA)
		})

		// Exempt from originVerifyMiddleware: ECS's own container health
		// check hits this over plain localhost, never through CloudFront.
		r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
			jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
		})

		r.Post("/webhooks/github", server.GitHubWebhook)
		r.Get("/github/callback", server.CompleteGitHubInstallation)
		r.Post("/contact", server.SubmitContactForm)

		// Protected Routes
		r.Group(func(r chi.Router) {
			r.Use(auth.Middleware(server.cfg.JWTSecret))
			r.Use(server.requireEnabledUser)

			r.Get("/user/me", server.GetCurrentUser)
			r.Put("/user/profile", server.UpdateProfile)
			r.Post("/user/change-password", server.ChangePassword)
			r.Post("/user/github/link", server.LinkGitHubLogin)

			r.Get("/github/install", server.StartGitHubInstallation)
			r.Get("/github/installations", server.ListGitHubInstallations)
			r.Get("/github/overview", server.GetGitHubOverview)
			r.Get("/github/plan", server.GetGitHubPlan)
			r.Get("/github/bulk-restore-candidates", server.ListBulkRestoreCandidates)
			r.Post("/github/bulk-restores", server.EnqueueBulkRestore)
			r.Get("/github/bulk-restores", server.ListBulkRestoreBatches)
			r.Get("/github/bulk-restores/{batchID}", server.GetBulkRestoreBatch)
			r.Get("/github/report-repositories", server.ListGitHubReportRepositories)
			r.Post("/github/reports", server.CreateGitHubReadinessReport)
			r.Get("/github/reports", server.ListGitHubReadinessReports)
			r.Get("/github/reports/{id}", server.GetGitHubReadinessReport)
			r.Get("/github/reports/{id}/pdf", server.DownloadGitHubReadinessReport)
			r.Get("/github/installations/{id}/repositories", server.ListGitHubRepositories)
			r.Get("/github/installations/{id}/repositories/selected", server.ListSelectedGitHubRepositories)
			r.Put("/github/installations/{id}/repositories/selection", server.UpdateGitHubRepositorySelection)
			r.Put("/github/installations/{id}/repositories/{repositoryID}/backup-interval", server.SetRepositoryBackupInterval)
			r.Get("/github/installations/{id}/storage", server.GetGitHubStorageDestination)
			r.Put("/github/installations/{id}/storage", server.SaveGitHubStorageDestination)
			r.Post("/github/installations/{id}/storage/test", server.TestGitHubStorageDestination)
			r.Get("/github/installations/{id}/backups", server.ListGitHubBackupRuns)
			r.Post("/github/installations/{id}/repositories/{repositoryID}/backups", server.EnqueueGitHubBackup)
			r.Post("/github/installations/{id}/backups/{backupRunID}/restore", server.EnqueueGitHubRestore)
			r.Post("/github/installations/{id}/backups/{backupRunID}/restore-to-new", server.RestoreGitHubToNewRepository)
			r.Get("/github/installations/{id}/restores", server.ListGitHubRestoreRuns)
			r.Delete("/github/installations/{id}", server.RemoveGitHubInstallation)

			// MFA Management (for non-Google accounts)
			r.Route("/mfa", func(r chi.Router) {
				r.Get("/setup", server.GenerateMFASetup)
				r.Post("/enable", server.EnableMFA)
				r.Post("/disable", server.DisableMFA)
			})

			// Organization Management
			r.Route("/organization", func(r chi.Router) {
				r.Get("/backup-interval", server.GetBackupInterval)
				r.Put("/backup-interval", server.SetBackupInterval)
				r.Get("/", server.GetCurrentOrg)
				r.Post("/", server.CreateOrganization)
				r.Put("/", server.UpdateOrganization)
				r.Delete("/", server.DeleteOrganization)
				r.Post("/transfer-ownership", server.TransferOwnership)
				r.Post("/members", server.InviteMember)
				r.Post("/members/{id}/resend", server.ResendInvite)
				r.Patch("/members/{id}", server.UpdateMemberRole)
				r.Delete("/members/{id}", server.RemoveMember)
			})

			r.Group(func(r chi.Router) {

				r.Route("/accounts", func(r chi.Router) {
					r.Get("/", server.ListAccounts)
					r.Post("/", server.AddAccount)
					r.Delete("/{id}", server.DeleteAccount)

					r.Get("/{id}/plans", server.ListBackupPlans)
					r.Get("/{id}/plans/{planId}", server.GetBackupPlanDetail)
					r.Get("/{id}/jobs", server.ListBackupJobs)
					r.Get("/{id}/recovery-points", server.ListRecoveryPoints)
				})

				// Multi-Cloud Estate Reports
				r.Route("/reports", func(r chi.Router) {
					r.Get("/estate", server.GenerateEstateReport)
					r.Post("/estate", server.GenerateEstateReport)
				})
			})

			// Super Admin (app-owner) Console
			r.Route("/superadmin", func(r chi.Router) {
				r.Get("/overview", server.GetSuperAdminOverview)
				r.Patch("/users/{id}/super-admin", server.SetUserSuperAdmin)
				r.Patch("/users/{id}/access", server.SetUserAccess)
			})
		})
	})

	return r
}

// originVerifyMiddleware rejects any request that doesn't carry the shared
// X-Origin-Verify secret supplied by a trusted reverse proxy. A blank secret
// disables the check; health checks remain accessible without the header.
func originVerifyMiddleware(secret string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if secret == "" {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/health" || r.Header.Get("X-Origin-Verify") == secret {
				next.ServeHTTP(w, r)
				return
			}
			http.Error(w, "Forbidden", http.StatusForbidden)
		})
	}
}
