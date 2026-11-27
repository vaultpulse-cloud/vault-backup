package githubapp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	apiBaseURL = "https://api.github.com"
	apiVersion = "2022-11-28"
)

type Client struct {
	appID      string
	privateKey string
	httpClient *http.Client
}

type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
}

type Repository struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	Size          int64  `json:"size"`
	Archived      bool   `json:"archived"`
}

type RepositorySnapshot struct {
	Repository       json.RawMessage `json:"repository"`
	DefaultBranch    string          `json:"default_branch"`
	BranchProtection json.RawMessage `json:"branch_protection,omitempty"`
	// BranchProtectionNote explains why BranchProtection is absent, when it is.
	BranchProtectionNote string    `json:"branch_protection_note,omitempty"`
	BackedUpAt           time.Time `json:"backed_up_at"`
}

type installationTokenResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func NewClient(appID, privateKey string) (*Client, error) {
	if strings.TrimSpace(appID) == "" || strings.TrimSpace(privateKey) == "" {
		return nil, fmt.Errorf("GitHub App ID and private key must both be configured")
	}
	return &Client{
		appID:      appID,
		privateKey: strings.ReplaceAll(privateKey, `\n`, "\n"),
		httpClient: &http.Client{Timeout: 20 * time.Second},
	}, nil
}

func (c *Client) appJWT() (string, error) {
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(c.privateKey))
	if err != nil {
		return "", fmt.Errorf("parse GitHub App private key: %w", err)
	}

	now := time.Now()
	claims := jwt.RegisteredClaims{
		Issuer:    c.appID,
		IssuedAt:  jwt.NewNumericDate(now.Add(-30 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signed, err := token.SignedString(key)
	if err != nil {
		return "", fmt.Errorf("sign GitHub App JWT: %w", err)
	}
	return signed, nil
}

// DeleteInstallation uninstalls the App from the GitHub account. An
// installation GitHub no longer knows about counts as already removed.
func (c *Client) DeleteInstallation(ctx context.Context, installationID int64) error {
	if installationID <= 0 {
		return fmt.Errorf("installation ID must be positive")
	}
	token, err := c.appJWT()
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/app/installations/%s", apiBaseURL, strconv.FormatInt(installationID, 10))
	if err := c.doJSON(ctx, http.MethodDelete, endpoint, token, nil, nil); err != nil && !IsInstallationGone(err) {
		return fmt.Errorf("uninstall GitHub App: %w", err)
	}
	return nil
}

func (c *Client) GetInstallation(ctx context.Context, installationID int64) (*Installation, error) {
	if installationID <= 0 {
		return nil, fmt.Errorf("installation ID must be positive")
	}
	token, err := c.appJWT()
	if err != nil {
		return nil, err
	}

	var installation Installation
	endpoint := fmt.Sprintf("%s/app/installations/%s", apiBaseURL, strconv.FormatInt(installationID, 10))
	if err := c.doJSON(ctx, http.MethodGet, endpoint, token, nil, &installation); err != nil {
		return nil, fmt.Errorf("get GitHub App installation: %w", err)
	}
	if installation.ID != installationID || installation.Account.ID <= 0 || installation.Account.Login == "" {
		return nil, fmt.Errorf("GitHub returned incomplete installation details")
	}
	return &installation, nil
}

func (c *Client) CreateInstallationToken(ctx context.Context, installationID int64) (string, time.Time, error) {
	return c.createInstallationToken(ctx, installationID, nil, map[string]string{"metadata": "read"})
}

func (c *Client) CreateRepositoryReadToken(ctx context.Context, installationID, repositoryID int64) (string, time.Time, error) {
	if repositoryID <= 0 {
		return "", time.Time{}, fmt.Errorf("repository ID must be positive")
	}
	return c.createInstallationToken(ctx, installationID, []int64{repositoryID}, map[string]string{
		"administration": "read",
		"contents":       "read",
		"metadata":       "read",
	})
}

func (c *Client) CreateRepositoryWriteToken(ctx context.Context, installationID, repositoryID int64) (string, time.Time, error) {
	return c.CreateRepositoryRestoreToken(ctx, installationID, repositoryID, false)
}

func (c *Client) CreateRepositoryRestoreToken(ctx context.Context, installationID, repositoryID int64, includeWorkflows bool) (string, time.Time, error) {
	if repositoryID <= 0 {
		return "", time.Time{}, fmt.Errorf("repository ID must be positive")
	}
	permissions := map[string]string{
		"contents": "write",
		"metadata": "read",
	}
	if includeWorkflows {
		permissions["workflows"] = "write"
	}
	return c.createInstallationToken(ctx, installationID, []int64{repositoryID}, permissions)
}

// ErrMissingAdministrationWrite means the App was not granted the repository
// Administration (write) permission needed to create repositories or change
// their default branch.
var ErrMissingAdministrationWrite = errors.New("the Vault Backup GitHub App needs the Administration (Read and write) repository permission; grant it in the App settings and approve the updated permissions on the GitHub account")

// CreateRepository creates an empty repository (no README, licence or
// .gitignore) owned by the installation account.
var ErrPersonalRepositoryCreation = errors.New("GitHub App installation tokens cannot create repositories in personal accounts; create an empty repository on GitHub without a README, licence or .gitignore, grant the Vault Backup App access, refresh repositories and choose Use existing repository")

func (c *Client) CreateRepository(ctx context.Context, installationID int64, ownerLogin, ownerType, name string, private bool, description string) (*Repository, error) {
	if !strings.EqualFold(ownerType, "Organization") {
		return nil, ErrPersonalRepositoryCreation
	}
	token, _, err := c.createInstallationToken(ctx, installationID, nil, map[string]string{"administration": "write", "metadata": "read"})
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity {
			return nil, ErrMissingAdministrationWrite
		}
		return nil, err
	}
	endpoint := apiBaseURL + "/orgs/" + url.PathEscape(ownerLogin) + "/repos"
	requestBody, err := json.Marshal(map[string]any{
		"name":        name,
		"description": description,
		"private":     private,
		"auto_init":   false,
	})
	if err != nil {
		return nil, fmt.Errorf("encode GitHub repository request: %w", err)
	}
	var repository Repository
	if err := c.doJSON(ctx, http.MethodPost, endpoint, token, bytes.NewReader(requestBody), &repository); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
			return nil, ErrMissingAdministrationWrite
		}
		return nil, fmt.Errorf("create GitHub repository: %w", err)
	}
	if repository.ID <= 0 || repository.FullName == "" {
		return nil, fmt.Errorf("GitHub returned incomplete repository details")
	}
	return &repository, nil
}

// SetDefaultBranch points a repository's default branch at an existing branch.
func (c *Client) SetDefaultBranch(ctx context.Context, installationID, repositoryID int64, fullName, branch string) error {
	parts := strings.Split(fullName, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || branch == "" {
		return fmt.Errorf("invalid repository or branch name")
	}
	token, _, err := c.createInstallationToken(ctx, installationID, []int64{repositoryID}, map[string]string{"administration": "write", "metadata": "read"})
	if err != nil {
		return err
	}
	requestBody, err := json.Marshal(map[string]string{"default_branch": branch})
	if err != nil {
		return err
	}
	endpoint := apiBaseURL + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	return c.doJSON(ctx, http.MethodPatch, endpoint, token, bytes.NewReader(requestBody), nil)
}

func (c *Client) createInstallationToken(ctx context.Context, installationID int64, repositoryIDs []int64, permissions map[string]string) (string, time.Time, error) {
	if installationID <= 0 {
		return "", time.Time{}, fmt.Errorf("installation ID must be positive")
	}
	token, err := c.appJWT()
	if err != nil {
		return "", time.Time{}, err
	}

	var response installationTokenResponse
	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", apiBaseURL, strconv.FormatInt(installationID, 10))
	requestBody, err := json.Marshal(struct {
		RepositoryIDs []int64           `json:"repository_ids,omitempty"`
		Permissions   map[string]string `json:"permissions,omitempty"`
	}{RepositoryIDs: repositoryIDs, Permissions: permissions})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("encode GitHub installation token request: %w", err)
	}
	if err := c.doJSON(ctx, http.MethodPost, endpoint, token, bytes.NewReader(requestBody), &response); err != nil {
		return "", time.Time{}, fmt.Errorf("create GitHub installation token: %w", err)
	}
	if response.Token == "" || response.ExpiresAt.IsZero() {
		return "", time.Time{}, fmt.Errorf("GitHub returned an incomplete installation token")
	}
	return response.Token, response.ExpiresAt, nil
}

func (c *Client) GetRepository(ctx context.Context, installationToken, fullName string) (*Repository, error) {
	parts := strings.Split(fullName, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("invalid GitHub repository name")
	}
	endpoint := apiBaseURL + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	var repository Repository
	if err := c.doJSON(ctx, http.MethodGet, endpoint, installationToken, nil, &repository); err != nil {
		return nil, fmt.Errorf("get GitHub repository: %w", err)
	}
	if repository.ID <= 0 || repository.FullName == "" {
		return nil, fmt.Errorf("GitHub returned incomplete repository details")
	}
	return &repository, nil
}

func (c *Client) ListRepositories(ctx context.Context, installationID int64) ([]Repository, error) {
	token, _, err := c.CreateInstallationToken(ctx, installationID)
	if err != nil {
		return nil, err
	}

	repositories := make([]Repository, 0)
	for page := 1; page <= 100; page++ {
		endpoint := fmt.Sprintf("%s/installation/repositories?per_page=100&page=%d", apiBaseURL, page)
		var response struct {
			Repositories []Repository `json:"repositories"`
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("create GitHub repository request: %w", err)
		}
		setHeaders(request, token)
		result, err := c.httpClient.Do(request)
		if err != nil {
			return nil, fmt.Errorf("list GitHub repositories: %w", err)
		}
		if result.StatusCode < 200 || result.StatusCode >= 300 {
			result.Body.Close()
			return nil, fmt.Errorf("list GitHub repositories: GitHub API returned HTTP %d", result.StatusCode)
		}
		err = json.NewDecoder(result.Body).Decode(&response)
		result.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("decode GitHub repository response: %w", err)
		}
		repositories = append(repositories, response.Repositories...)
		if len(response.Repositories) < 100 {
			return repositories, nil
		}
	}
	return nil, fmt.Errorf("GitHub installation has more than 10,000 repositories; repository listing limit reached")
}

func (c *Client) RepositorySnapshot(ctx context.Context, installationToken, fullName, defaultBranch string) (*RepositorySnapshot, error) {
	parts := strings.Split(fullName, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("invalid GitHub repository name")
	}
	var repository json.RawMessage
	endpoint := apiBaseURL + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	if err := c.doJSON(ctx, http.MethodGet, endpoint, installationToken, nil, &repository); err != nil {
		return nil, fmt.Errorf("get GitHub repository settings: %w", err)
	}
	if !json.Valid(repository) {
		return nil, fmt.Errorf("GitHub returned invalid repository settings")
	}
	snapshot := &RepositorySnapshot{
		Repository:    repository,
		DefaultBranch: defaultBranch,
		BackedUpAt:    time.Now().UTC(),
	}
	if defaultBranch == "" {
		return snapshot, nil
	}
	branchEndpoint := endpoint + "/branches/" + url.PathEscape(defaultBranch) + "/protection"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, branchEndpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create branch protection request: %w", err)
	}
	setHeaders(request, installationToken)
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("get GitHub branch protection: %w", err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNotFound:
		snapshot.BranchProtectionNote = "default branch is not protected"
		return snapshot, nil
	case http.StatusForbidden:
		// GitHub returns 403 when branch protection is unavailable for the
		// repository's plan (e.g. private repos on GitHub Free). The Git data
		// is still worth backing up, so record why the settings are missing.
		var body struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&body)
		snapshot.BranchProtectionNote = "branch protection not available to Vault Backup (GitHub HTTP 403)"
		if body.Message != "" {
			snapshot.BranchProtectionNote += ": " + body.Message
		}
		return snapshot, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("get GitHub branch protection: GitHub API returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(&snapshot.BranchProtection); err != nil {
		return nil, fmt.Errorf("decode GitHub branch protection: %w", err)
	}
	return snapshot, nil
}

func VerifyWebhookSignature(secret string, body []byte, signature string) bool {
	if secret == "" || !strings.HasPrefix(signature, "sha256=") {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hmac.Equal(provided, mac.Sum(nil))
}

// APIError is a non-2xx response from the GitHub API.
type APIError struct {
	StatusCode int
	// Message is GitHub's error message, e.g. "name already exists on this account".
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("GitHub API returned HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("GitHub API returned HTTP %d", e.StatusCode)
}

// IsInstallationGone reports whether GitHub no longer recognises the App
// installation, e.g. after it was uninstalled while webhooks were unreachable.
func IsInstallationGone(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

func doJSON(ctx context.Context, client *http.Client, method, endpoint, bearer string, body *bytes.Reader, output any) error {
	var requestBody *bytes.Reader
	if body != nil {
		requestBody = body
	} else {
		requestBody = bytes.NewReader(nil)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, requestBody)
	if err != nil {
		return fmt.Errorf("create GitHub API request: %w", err)
	}
	setHeaders(request, bearer)
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("send GitHub API request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &APIError{StatusCode: response.StatusCode, Message: githubErrorMessage(response.Body)}
	}
	if output == nil {
		return nil
	}
	if err := json.NewDecoder(response.Body).Decode(output); err != nil {
		return fmt.Errorf("decode GitHub API response: %w", err)
	}
	return nil
}

// githubErrorMessage extracts GitHub's error text, including validation
// details such as "name already exists on this account".
func githubErrorMessage(body io.Reader) string {
	var payload struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&payload); err != nil {
		return ""
	}
	message := payload.Message
	for _, detail := range payload.Errors {
		if detail.Message != "" {
			message += "; " + detail.Message
		}
	}
	if len(message) > 300 {
		message = message[:300]
	}
	return message
}

func (c *Client) doJSON(ctx context.Context, method, endpoint, bearer string, body *bytes.Reader, output any) error {
	return doJSON(ctx, c.httpClient, method, endpoint, bearer, body, output)
}

func setHeaders(request *http.Request, bearer string) {
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	request.Header.Set("User-Agent", "VaultBackup-GitHub-Backup")
	if request.Method == http.MethodPost || request.Method == http.MethodPatch {
		request.Header.Set("Content-Type", "application/json")
	}
}

func InstallationURL(slug, state string) (string, error) {
	if strings.TrimSpace(slug) == "" || strings.TrimSpace(state) == "" {
		return "", fmt.Errorf("GitHub App slug and state are required")
	}
	return "https://github.com/apps/" + url.PathEscape(slug) +
		"/installations/new?state=" + url.QueryEscape(state), nil
}
