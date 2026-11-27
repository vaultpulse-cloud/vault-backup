package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/pquerna/otp/totp"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const githubOAuthCookie = "vaultpulse_github_oauth"
const githubMFACookie = "vaultpulse_github_mfa"

type githubLoginState struct {
	Purpose  string `json:"purpose"`
	Nonce    string `json:"nonce,omitempty"`
	Verifier string `json:"verifier,omitempty"`
	UserID   string `json:"id,omitempty"`
	Expires  int64  `json:"expires"`
}

func (s *Server) githubOAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID: s.cfg.GitHubClientID, ClientSecret: s.cfg.GitHubClientSecret,
		RedirectURL: strings.TrimRight(s.cfg.BackendURL, "/") + "/api/v1/auth/github/callback",
		Scopes:      []string{"read:user", "user:email"}, Endpoint: github.Endpoint,
	}
}

func (s *Server) setGitHubLoginCookie(w http.ResponseWriter, name string, state githubLoginState) {
	payload, _ := json.Marshal(state)
	value := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(s.cfg.JWTSecret))
	mac.Write([]byte(value))
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)),
		Path: "/api/v1/auth/github", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.cfg.BackendURL, "https://"), MaxAge: int(time.Until(time.Unix(state.Expires, 0)).Seconds()),
	})
}

func (s *Server) clearGitHubLoginCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Path: "/api/v1/auth/github", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.cfg.BackendURL, "https://")})
}

func (s *Server) readGitHubLoginCookie(r *http.Request, name, purpose string) (githubLoginState, error) {
	var state githubLoginState
	cookie, err := r.Cookie(name)
	if err != nil {
		return state, err
	}
	value, signature, found := strings.Cut(cookie.Value, ".")
	provided, err := base64.RawURLEncoding.DecodeString(signature)
	mac := hmac.New(sha256.New, []byte(s.cfg.JWTSecret))
	mac.Write([]byte(value))
	if !found || err != nil || !hmac.Equal(provided, mac.Sum(nil)) {
		return state, errors.New("invalid login cookie")
	}
	payload, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(payload, &state); err != nil {
		return state, err
	}
	if state.Purpose != purpose || state.Expires <= time.Now().Unix() {
		return state, errors.New("expired or invalid login cookie")
	}
	return state, nil
}

func (s *Server) githubLoginURL(w http.ResponseWriter, userID string) (string, error) {
	cfg := s.githubOAuthConfig()
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return "", errors.New("GitHub sign-in is not configured")
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("generate OAuth state: %w", err)
	}
	state := githubLoginState{Purpose: "oauth", Nonce: base64.RawURLEncoding.EncodeToString(random),
		Verifier: oauth2.GenerateVerifier(), UserID: userID, Expires: time.Now().Add(10 * time.Minute).Unix()}
	s.setGitHubLoginCookie(w, githubOAuthCookie, state)
	return cfg.AuthCodeURL(state.Nonce, oauth2.S256ChallengeOption(state.Verifier)), nil
}

func (s *Server) GitHubLogin(w http.ResponseWriter, r *http.Request) {
	target, err := s.githubLoginURL(w, "")
	if err != nil {
		log.Printf("Could not start GitHub sign-in: %v", err)
		jsonError(w, http.StatusServiceUnavailable, "GitHub sign-in is not configured or temporarily unavailable")
		return
	}
	http.Redirect(w, r, target, http.StatusTemporaryRedirect)
}

func (s *Server) LinkGitHubLogin(w http.ResponseWriter, r *http.Request) {
	// Explicitly validate a real session: the generic middleware has a dev-user fallback.
	claims, err := auth.ParseJWT(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), s.cfg.JWTSecret)
	if err != nil || claims.UserID == "" {
		jsonError(w, http.StatusUnauthorized, "Sign in before linking GitHub")
		return
	}
	var user models.User
	if err := s.db.First(&user, "id = ?", claims.UserID).Error; err != nil {
		jsonError(w, http.StatusUnauthorized, "Account not found")
		return
	}
	target, err := s.githubLoginURL(w, user.ID)
	if err != nil {
		log.Printf("Could not start GitHub linking: %v", err)
		jsonError(w, http.StatusServiceUnavailable, "GitHub sign-in is not configured or temporarily unavailable")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"url": target})
}

type githubLoginProfile struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

type githubLoginEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

func verifiedGitHubEmail(emails []githubLoginEmail) string {
	for _, email := range emails {
		if email.Primary && email.Verified {
			address := strings.ToLower(strings.TrimSpace(email.Email))
			if strings.Contains(address, "@") {
				return address
			}
		}
	}
	return ""
}

func fetchGitHubLoginJSON(ctx context.Context, client *http.Client, path string, result any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com"+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub profile request returned HTTP %d", response.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(result)
}

var errGitHubEmailExists = errors.New("an account already uses this email; sign in with your existing method, then link GitHub in Settings")
var errGitHubAlreadyLinked = errors.New("this GitHub identity is already linked to another Vault Backup account")

func (s *Server) resolveGitHubUser(profile githubLoginProfile, email, linkUserID string) (*models.User, error) {
	githubID := strconv.FormatInt(profile.ID, 10)
	var user models.User
	err := s.db.Transaction(func(tx *gorm.DB) error {
		err := tx.Where("git_hub_id = ?", githubID).First(&user).Error
		if err == nil {
			if linkUserID != "" && user.ID != linkUserID {
				return errGitHubAlreadyLinked
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if linkUserID != "" {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, "id = ?", linkUserID).Error; err != nil {
				return err
			}
			if user.GitHubID != nil && *user.GitHubID != githubID {
				return errGitHubAlreadyLinked
			}
			return tx.Model(&user).Update("git_hub_id", githubID).Error
		}
		var count int64
		if err := tx.Model(&models.User{}).Where("lower(email) = ?", email).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			var invited models.User
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("lower(email) = ?", email).First(&invited).Error; err != nil {
				return err
			}
			if invited.PasswordHash == "" && invited.GoogleID == nil && invited.GitHubID == nil {
				var pending int64
				if err := tx.Model(&models.OrgMember{}).Where("user_id = ? AND status = ?", invited.ID, models.MemberStatusPending).Count(&pending).Error; err != nil {
					return err
				}
				// The verified GitHub email can claim an invitation-only placeholder,
				// but must never auto-link an already authenticated account.
				if pending > 0 {
					user = invited
					return tx.Model(&user).Updates(map[string]any{"git_hub_id": githubID, "name": profile.Login, "avatar_url": profile.AvatarURL}).Error
				}
			}
			return errGitHubEmailExists
		}
		name := profile.Name
		if strings.TrimSpace(name) == "" {
			name = profile.Login
		}
		user = models.User{ID: "usr-" + uuid.NewString(), Email: email, Name: name, AvatarURL: profile.AvatarURL, GitHubID: &githubID}
		return tx.Create(&user).Error
	})
	return &user, err
}

func (s *Server) githubAuthRedirect(w http.ResponseWriter, r *http.Request, key, value string) {
	target, err := url.Parse(s.cfg.FrontendURL)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Frontend URL is invalid")
		return
	}
	if key == "token" {
		target.Fragment = url.Values{"token": {value}}.Encode()
	} else {
		query := target.Query()
		query.Set(key, value)
		target.RawQuery = query.Encode()
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func (s *Server) GitHubLoginCallback(w http.ResponseWriter, r *http.Request) {
	state, err := s.readGitHubLoginCookie(r, githubOAuthCookie, "oauth")
	s.clearGitHubLoginCookie(w, githubOAuthCookie)
	if err != nil || state.Nonce == "" || subtle.ConstantTimeCompare([]byte(state.Nonce), []byte(r.URL.Query().Get("state"))) != 1 {
		s.githubAuthRedirect(w, r, "auth_error", "GitHub sign-in expired or was invalid. Please try again.")
		return
	}
	if r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
		s.githubAuthRedirect(w, r, "auth_error", "GitHub sign-in was cancelled. Please try again.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	token, err := s.githubOAuthConfig().Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(state.Verifier))
	if err != nil {
		log.Printf("GitHub OAuth exchange failed")
		s.githubAuthRedirect(w, r, "auth_error", "Could not authenticate with GitHub. Please try again.")
		return
	}
	client := s.githubOAuthConfig().Client(ctx, token)
	var profile githubLoginProfile
	var emails []githubLoginEmail
	if err := fetchGitHubLoginJSON(ctx, client, "/user", &profile); err != nil || profile.ID <= 0 {
		log.Printf("GitHub sign-in could not load a valid profile")
		s.githubAuthRedirect(w, r, "auth_error", "Could not load your GitHub profile.")
		return
	}
	if err := fetchGitHubLoginJSON(ctx, client, "/user/emails", &emails); err != nil || verifiedGitHubEmail(emails) == "" {
		log.Printf("GitHub sign-in could not load a verified primary email")
		s.githubAuthRedirect(w, r, "auth_error", "GitHub sign-in requires a verified primary email address on GitHub.")
		return
	}
	user, err := s.resolveGitHubUser(profile, verifiedGitHubEmail(emails), state.UserID)
	if err != nil {
		message := "Could not create or link your account. Please try again."
		if errors.Is(err, errGitHubEmailExists) || errors.Is(err, errGitHubAlreadyLinked) {
			message = err.Error()
		} else {
			log.Printf("GitHub account resolution failed: %v", err)
		}
		s.githubAuthRedirect(w, r, "auth_error", message)
		return
	}
	if user.IsBlocked {
		s.githubAuthRedirect(w, r, "auth_error", "Your account access has been blocked. Contact support.")
		return
	}
	if user.MFAEnabled {
		s.setGitHubLoginCookie(w, githubMFACookie, githubLoginState{Purpose: "mfa", UserID: user.ID, Expires: time.Now().Add(5 * time.Minute).Unix()})
		s.githubAuthRedirect(w, r, "github_mfa", "1")
		return
	}
	s.finishGitHubLogin(w, r, user)
}

func (s *Server) finishGitHubLogin(w http.ResponseWriter, r *http.Request, user *models.User) {
	if user.IsBlocked {
		s.githubAuthRedirect(w, r, "auth_error", "Your account access has been blocked. Contact support.")
		return
	}
	if err := s.activatePendingMemberships(user.ID); err != nil {
		log.Printf("GitHub sign-in invitation activation failed: %v", err)
		s.githubAuthRedirect(w, r, "auth_error", "Could not activate your invitations. Please try again.")
		return
	}
	token, err := auth.GenerateJWT(user, s.cfg.JWTSecret)
	if err != nil {
		s.githubAuthRedirect(w, r, "auth_error", "Could not create a session.")
		return
	}
	s.clearGitHubLoginCookie(w, githubMFACookie)
	s.githubAuthRedirect(w, r, "token", token)
}

func (s *Server) GitHubLoginMFA(w http.ResponseWriter, r *http.Request) {
	state, err := s.readGitHubLoginCookie(r, githubMFACookie, "mfa")
	if err != nil || state.UserID == "" {
		jsonError(w, http.StatusUnauthorized, "GitHub sign-in expired. Please start again.")
		return
	}
	var request MFAVerifyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil {
		jsonError(w, http.StatusBadRequest, "Invalid MFA request")
		return
	}
	var user models.User
	if err := s.db.First(&user, "id = ?", state.UserID).Error; err != nil {
		jsonError(w, http.StatusUnauthorized, "Account not found")
		return
	}
	if user.IsBlocked {
		jsonError(w, http.StatusForbidden, "Your account access has been blocked. Contact support.")
		return
	}
	if !user.MFAEnabled || !totp.Validate(request.Code, user.MFASecret) {
		jsonError(w, http.StatusUnauthorized, "Invalid MFA code")
		return
	}
	s.clearGitHubLoginCookie(w, githubMFACookie)
	if err := s.activatePendingMemberships(user.ID); err != nil {
		log.Printf("GitHub MFA invitation activation failed: %v", err)
		jsonError(w, http.StatusInternalServerError, "Could not activate invitations. Please sign in again.")
		return
	}
	token, err := auth.GenerateJWT(&user, s.cfg.JWTSecret)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "Failed to create session")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"token": token})
}
