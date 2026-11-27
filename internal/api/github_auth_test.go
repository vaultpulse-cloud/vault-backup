package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kamilczarnecki/cloudbackup/internal/auth"
	"github.com/kamilczarnecki/cloudbackup/internal/config"
	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"github.com/pquerna/otp/totp"
	"golang.org/x/oauth2"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func githubAuthTestServer() *Server {
	return NewServer(nil, &config.Config{
		JWTSecret: "test-only-secret", GitHubClientID: "client-id", GitHubClientSecret: "client-secret",
		BackendURL: "https://example.com", FrontendURL: "https://example.com",
	})
}

func TestGitHubLoginState(t *testing.T) {
	s := githubAuthTestServer()
	w := httptest.NewRecorder()
	s.GitHubLogin(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/login", nil))
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("login status: %d", w.Code)
	}
	target, _ := url.Parse(w.Header().Get("Location"))
	if target.Query().Get("code_challenge_method") != "S256" || target.Query().Get("code_challenge") == "" ||
		target.Query().Get("scope") != "read:user user:email" ||
		target.Query().Get("redirect_uri") != "https://example.com/api/v1/auth/github/callback" {
		t.Fatalf("unexpected authorize URL: %s", target)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatal("OAuth cookie must be secure, HttpOnly and SameSite=Lax")
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback", nil)
	r.AddCookie(cookie)
	state, err := s.readGitHubLoginCookie(r, githubOAuthCookie, "oauth")
	if err != nil || state.Nonce != target.Query().Get("state") || state.Verifier == "" {
		t.Fatalf("state mismatch: %+v %v", state, err)
	}
	w2 := httptest.NewRecorder()
	s.GitHubLogin(w2, httptest.NewRequest(http.MethodGet, "/", nil))
	if w2.Header().Get("Location") == w.Header().Get("Location") {
		t.Fatal("OAuth state must be unique per attempt")
	}
	for _, tc := range []struct {
		name string
		edit func(*http.Cookie)
	}{
		{"tampered", func(c *http.Cookie) { c.Value += "tampered" }},
		{"mismatched state", func(c *http.Cookie) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := *cookie
			tc.edit(&copy)
			r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?state=wrong&code=code", nil)
			r.AddCookie(&copy)
			response := httptest.NewRecorder()
			s.GitHubLoginCallback(response, r)
			location, _ := url.Parse(response.Header().Get("Location"))
			if location.Query().Get("auth_error") == "" {
				t.Fatal("invalid state must be rejected before token exchange")
			}
		})
	}
	expired := httptest.NewRecorder()
	s.setGitHubLoginCookie(expired, githubOAuthCookie, githubLoginState{Purpose: "oauth", Expires: time.Now().Add(-time.Minute).Unix()})
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(expired.Result().Cookies()[0])
	if _, err := s.readGitHubLoginCookie(r, githubOAuthCookie, "oauth"); err == nil {
		t.Fatal("expired state was accepted")
	}
	if _, err := s.readGitHubLoginCookie(httptest.NewRequest(http.MethodGet, "/", nil), githubOAuthCookie, "oauth"); err == nil {
		t.Fatal("missing state was accepted")
	}
	wrongPurpose := httptest.NewRequest(http.MethodGet, "/", nil)
	wrongPurpose.AddCookie(cookie)
	if _, err := s.readGitHubLoginCookie(wrongPurpose, githubOAuthCookie, "mfa"); err == nil {
		t.Fatal("OAuth state must not be usable as an MFA challenge")
	}
	denied := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?error=access_denied&state="+state.Nonce, nil)
	denied.AddCookie(cookie)
	cancelled := httptest.NewRecorder()
	s.GitHubLoginCallback(cancelled, denied)
	location, _ := url.Parse(cancelled.Header().Get("Location"))
	if !strings.Contains(location.Query().Get("auth_error"), "cancelled") {
		t.Fatal("OAuth denial must be surfaced")
	}
	s.cfg.GitHubClientSecret = ""
	w = httptest.NewRecorder()
	s.GitHubLogin(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("missing credentials must fail explicitly")
	}
}

func TestVerifiedGitHubEmail(t *testing.T) {
	emails := []githubLoginEmail{
		{Email: "unverified@example.com", Primary: true},
		{Email: "secondary@example.com", Verified: true},
		{Email: " VERIFIED@Example.com ", Primary: true, Verified: true},
	}
	if got := verifiedGitHubEmail(emails); got != "verified@example.com" {
		t.Fatalf("email = %q", got)
	}
	if verifiedGitHubEmail(emails[:2]) != "" {
		t.Fatal("must reject unverified or non-primary email")
	}
}

func TestGitHubLinkRequiresRealSession(t *testing.T) {
	s := githubAuthTestServer()
	w := httptest.NewRecorder()
	s.LinkGitHubLogin(w, httptest.NewRequest(http.MethodPost, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatal("missing JWT must not use development auth fallback")
	}
}

type githubOAuthTestTransport func(*http.Request) (*http.Response, error)

func (f githubOAuthTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPostgresGitHubLogin(t *testing.T) {
	dsn := os.Getenv("VAULTPULSE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VAULTPULSE_TEST_DATABASE_URL not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.User{}, &models.Organization{}, &models.OrgMember{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	s := githubAuthTestServer()
	s.db = tx
	email := uuid.NewString() + "@example.com"
	profile := githubLoginProfile{ID: int64(uuid.New().ID()), Login: "test-login", Name: "GitHub User"}
	client := &http.Client{Transport: githubOAuthTestTransport(func(r *http.Request) (*http.Response, error) {
		body := ""
		switch r.URL.Path {
		case "/login/oauth/access_token":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if r.Form.Get("code_verifier") == "" {
				t.Fatal("token exchange must include PKCE verifier")
			}
			body = `{"access_token":"test-oauth-token","token_type":"bearer"}`
		case "/user":
			if r.Header.Get("Authorization") != "Bearer test-oauth-token" {
				t.Fatal("profile must use token in Authorization header")
			}
			data, _ := json.Marshal(profile)
			body = string(data)
		case "/user/emails":
			data, _ := json.Marshal([]githubLoginEmail{{Email: email, Primary: true, Verified: true}})
			body = string(data)
		default:
			t.Fatalf("unexpected request: %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	callback := func() *httptest.ResponseRecorder {
		start := httptest.NewRecorder()
		s.GitHubLogin(start, httptest.NewRequest(http.MethodGet, "/", nil))
		target, _ := url.Parse(start.Header().Get("Location"))
		r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=test&state="+target.Query().Get("state"), nil)
		r.AddCookie(start.Result().Cookies()[0])
		r = r.WithContext(context.WithValue(r.Context(), oauth2.HTTPClient, client))
		w := httptest.NewRecorder()
		s.GitHubLoginCallback(w, r)
		return w
	}
	w := callback()
	target, _ := url.Parse(w.Header().Get("Location"))
	fragment, _ := url.ParseQuery(target.Fragment)
	claims, err := auth.ParseJWT(fragment.Get("token"), s.cfg.JWTSecret)
	if err != nil || claims.Email != email || target.Query().Get("token") != "" {
		t.Fatalf("callback did not return valid fragment session: %s, %v", target, err)
	}
	var user models.User
	if err := tx.First(&user, "id = ?", claims.UserID).Error; err != nil || user.GitHubID == nil || user.PasswordHash != "" {
		t.Fatalf("GitHub user not created correctly: %v", err)
	}
	var organizations int64
	tx.Model(&models.OrgMember{}).Where("user_id = ?", user.ID).Count(&organizations)
	if organizations != 0 {
		t.Fatal("signup must not create a workspace")
	}
	again, err := s.resolveGitHubUser(profile, "changed@example.com", "")
	if err != nil || again.ID != user.ID || again.Email != email {
		t.Fatalf("stable ID login must preserve account/email: %v", err)
	}
	collision := profile
	collision.ID++
	if _, err := s.resolveGitHubUser(collision, email, ""); err != errGitHubEmailExists {
		t.Fatalf("email collision must require explicit linking: %v", err)
	}
	existing := models.User{ID: uuid.NewString(), Email: uuid.NewString() + "@example.com", PasswordHash: "test-hash", IsSuperAdmin: true}
	if err := tx.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.resolveGitHubUser(collision, email, existing.ID); err != nil {
		t.Fatalf("explicit linking: %v", err)
	}
	linked, err := s.resolveGitHubUser(collision, email, "")
	if err != nil || linked.ID != existing.ID || !linked.IsSuperAdmin || linked.PasswordHash != "test-hash" {
		t.Fatalf("linking must preserve account privileges/password: %v", err)
	}
	if _, err := s.resolveGitHubUser(profile, email, existing.ID); err != errGitHubAlreadyLinked {
		t.Fatalf("cannot link another user's identity: %v", err)
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Test", AccountName: email})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&user).Updates(map[string]any{"mfa_enabled": true, "mfa_secret": key.Secret()}).Error; err != nil {
		t.Fatal(err)
	}
	w = callback()
	target, _ = url.Parse(w.Header().Get("Location"))
	if target.Query().Get("github_mfa") != "1" || target.Fragment != "" {
		t.Fatalf("MFA login must not issue session: %s", target)
	}
	var challenge *http.Cookie
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == githubMFACookie && cookie.MaxAge > 0 {
			challenge = cookie
		}
	}
	if challenge == nil {
		t.Fatal("MFA challenge cookie missing")
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/github/mfa", strings.NewReader(`{"code":"bad"}`))
	r.AddCookie(challenge)
	failed := httptest.NewRecorder()
	s.GitHubLoginMFA(failed, r)
	if failed.Code != http.StatusUnauthorized {
		t.Fatal("incorrect MFA code must be rejected")
	}
	code, _ := totp.GenerateCode(key.Secret(), time.Now())
	r = httptest.NewRequest(http.MethodPost, "/api/v1/auth/github/mfa", strings.NewReader(`{"code":"`+code+`"}`))
	r.AddCookie(challenge)
	success := httptest.NewRecorder()
	s.GitHubLoginMFA(success, r)
	if success.Code != http.StatusOK || !strings.Contains(success.Body.String(), `"token"`) {
		t.Fatalf("MFA login failed: %s", success.Body.String())
	}
}
