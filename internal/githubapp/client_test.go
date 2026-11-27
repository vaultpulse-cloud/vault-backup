package githubapp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestVerifyWebhookSignature(t *testing.T) {
	body := []byte(`{"action":"deleted"}`)
	secret := "test-webhook-secret"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if !VerifyWebhookSignature(secret, body, signature) {
		t.Fatal("expected valid signature to pass")
	}
	if VerifyWebhookSignature(secret, body, "sha256="+hex.EncodeToString([]byte("wrong"))) {
		t.Fatal("expected invalid signature to fail")
	}
	if VerifyWebhookSignature("", body, signature) {
		t.Fatal("expected empty secret to fail")
	}
}

func TestInstallationURL(t *testing.T) {
	got, err := InstallationURL("vaultpulse-app", "state+with/slash")
	if err != nil {
		t.Fatalf("InstallationURL returned error: %v", err)
	}
	want := "https://github.com/apps/vaultpulse-app/installations/new?state=state%2Bwith%2Fslash"
	if got != want {
		t.Fatalf("InstallationURL() = %q, want %q", got, want)
	}
}

func TestInstallationURLRequiresInputs(t *testing.T) {
	if _, err := InstallationURL("", "state"); err == nil {
		t.Fatal("expected missing slug to fail")
	}
	if _, err := InstallationURL("slug", ""); err == nil {
		t.Fatal("expected missing state to fail")
	}
}

func TestAppJWTUsesAppIDIssuerAndRS256(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})
	client, err := NewClient("12345", string(pemBytes))
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}

	signed, err := client.appJWT()
	if err != nil {
		t.Fatalf("appJWT returned error: %v", err)
	}
	parsed, err := jwt.Parse(signed, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodRS256 {
			t.Fatalf("JWT algorithm = %v, want RS256", token.Header["alg"])
		}
		return &privateKey.PublicKey, nil
	})
	if err != nil {
		t.Fatalf("parse signed App JWT: %v", err)
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok || claims["iss"] != "12345" {
		t.Fatalf("JWT issuer = %v, want GitHub App ID", claims["iss"])
	}
}

func TestRepositoryWriteTokenIsScopedToOneRepository(t *testing.T) {
	testRepositoryRestoreToken(t, false)
}

func TestRepositoryRestoreTokenIncludesWorkflows(t *testing.T) {
	testRepositoryRestoreToken(t, true)
}

func testRepositoryRestoreToken(t *testing.T, workflows bool) {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})
	client, err := NewClient("12345", string(pemBytes))
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}
	client.httpClient = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost {
			t.Errorf("request method = %s, want POST", request.Method)
		}
		var body struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("decode token request: %v", err)
		}
		if len(body.RepositoryIDs) != 1 || body.RepositoryIDs[0] != 789 {
			t.Errorf("repository scope = %v, want [789]", body.RepositoryIDs)
		}
		expectedCount := 2
		if workflows {
			expectedCount++
			if body.Permissions["workflows"] != "write" {
				t.Errorf("permissions = %v, want workflows:write", body.Permissions)
			}
		}
		if body.Permissions["contents"] != "write" || body.Permissions["metadata"] != "read" || len(body.Permissions) != expectedCount {
			t.Errorf("unexpected restore permissions: %v", body.Permissions)
		}
		responseBody := `{"token":"scoped-token","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`
		return &http.Response{
			StatusCode: http.StatusCreated,
			Body:       io.NopCloser(strings.NewReader(responseBody)),
			Header:     make(http.Header),
		}, nil
	})}

	var token string
	if workflows {
		token, _, err = client.CreateRepositoryRestoreToken(t.Context(), 123, 789, true)
	} else {
		token, _, err = client.CreateRepositoryWriteToken(t.Context(), 123, 789)
	}
	if err != nil {
		t.Fatalf("CreateRepositoryWriteToken returned error: %v", err)
	}
	if token != "scoped-token" {
		t.Fatalf("token = %q, want scoped-token", token)
	}
}

func TestIsInstallationGone(t *testing.T) {
	if !IsInstallationGone(fmt.Errorf("create GitHub installation token: %w", &APIError{StatusCode: http.StatusNotFound})) {
		t.Fatal("expected wrapped 404 to be reported as a removed installation")
	}
	if IsInstallationGone(&APIError{StatusCode: http.StatusForbidden}) || IsInstallationGone(errors.New("network down")) {
		t.Fatal("only GitHub 404 responses mean the installation is gone")
	}
}

func TestRepositorySnapshotToleratesUnavailableBranchProtection(t *testing.T) {
	for status, wantNote := range map[int]string{
		http.StatusForbidden: "Upgrade to GitHub Pro",
		http.StatusNotFound:  "not protected",
	} {
		client := &Client{httpClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			if strings.HasSuffix(request.URL.Path, "/protection") {
				return &http.Response{StatusCode: status, Header: http.Header{},
					Body: io.NopCloser(strings.NewReader(`{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`))}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"private":true}`))}, nil
		})}}
		snapshot, err := client.RepositorySnapshot(context.Background(), "token", "owner/repo", "main")
		if err != nil {
			t.Fatalf("HTTP %d: %v", status, err)
		}
		if snapshot.BranchProtection != nil || !strings.Contains(snapshot.BranchProtectionNote, wantNote) {
			t.Fatalf("HTTP %d: unexpected snapshot %+v", status, snapshot)
		}
	}

	client := &Client{httpClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if strings.HasSuffix(request.URL.Path, "/protection") {
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}}
	if _, err := client.RepositorySnapshot(context.Background(), "token", "owner/repo", "main"); err == nil {
		t.Fatal("server errors must still fail the snapshot")
	}
}

func TestCreateRepositoryUsesAccountEndpointAndEmptyRepository(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})
	for _, testCase := range []struct {
		ownerType string
		wantPath  string
	}{
		{"Organization", "/orgs/acme/repos"},
	} {
		client, err := NewClient("12345", string(pemBytes))
		if err != nil {
			t.Fatalf("NewClient returned error: %v", err)
		}
		client.httpClient = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			respond := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			}
			if strings.HasSuffix(request.URL.Path, "/access_tokens") {
				var body struct {
					Permissions map[string]string `json:"permissions"`
				}
				_ = json.NewDecoder(request.Body).Decode(&body)
				if body.Permissions["administration"] != "write" {
					t.Errorf("token permissions = %v, want administration:write", body.Permissions)
				}
				return respond(http.StatusCreated, `{"token":"t","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)
			}
			if request.URL.Path != testCase.wantPath {
				t.Errorf("path = %s, want %s", request.URL.Path, testCase.wantPath)
			}
			var body map[string]any
			_ = json.NewDecoder(request.Body).Decode(&body)
			if body["name"] != "restored" || body["private"] != true || body["auto_init"] != false {
				t.Errorf("create body = %v", body)
			}
			return respond(http.StatusCreated, `{"id":42,"full_name":"acme/restored","private":true,"default_branch":"main","size":0}`)
		})}
		repository, err := client.CreateRepository(t.Context(), 1, "acme", testCase.ownerType, "restored", true, "")
		if err != nil {
			t.Fatalf("CreateRepository(%s) returned error: %v", testCase.ownerType, err)
		}
		if repository.ID != 42 || repository.FullName != "acme/restored" {
			t.Fatalf("repository = %+v", repository)
		}
	}
}

func TestCreateRepositoryReportsMissingPermissionAndValidationMessage(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})
	for _, testCase := range []struct {
		tokenStatus, createStatus int
		createBody                string
		check                     func(error) bool
	}{
		{http.StatusUnprocessableEntity, 0, "", func(err error) bool { return errors.Is(err, ErrMissingAdministrationWrite) }},
		{http.StatusCreated, http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, func(err error) bool { return errors.Is(err, ErrMissingAdministrationWrite) }},
		{http.StatusCreated, http.StatusUnprocessableEntity, `{"message":"Repository creation failed.","errors":[{"message":"name already exists on this account"}]}`, func(err error) bool {
			var apiErr *APIError
			return errors.As(err, &apiErr) && strings.Contains(apiErr.Message, "name already exists")
		}},
	} {
		client, err := NewClient("12345", string(pemBytes))
		if err != nil {
			t.Fatalf("NewClient returned error: %v", err)
		}
		client.httpClient = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			if strings.HasSuffix(request.URL.Path, "/access_tokens") {
				body := `{"token":"t","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`
				if testCase.tokenStatus != http.StatusCreated {
					body = `{"message":"The permissions requested are not granted to this installation."}`
				}
				return &http.Response{StatusCode: testCase.tokenStatus, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			}
			return &http.Response{StatusCode: testCase.createStatus, Body: io.NopCloser(strings.NewReader(testCase.createBody)), Header: make(http.Header)}, nil
		})}
		_, err = client.CreateRepository(t.Context(), 1, "octocat", "Organization", "restored", true, "")
		if err == nil || !testCase.check(err) {
			t.Fatalf("CreateRepository error = %v (token %d, create %d)", err, testCase.tokenStatus, testCase.createStatus)
		}
	}
}
