package githubapp

import (
	"errors"
	"net/http"
	"testing"
)

func TestCreatePersonalRepositoryRejectedBeforeTokenRequest(t *testing.T) {
	client, err := NewClient("12345", "unused-key")
	if err != nil {
		t.Fatal(err)
	}
	client.httpClient = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		t.Fatal("personal repository creation must not request a token or call /user/repos")
		return nil, nil
	})}
	for _, ownerType := range []string{"User", "user", ""} {
		_, err := client.CreateRepository(t.Context(), 1, "octocat", ownerType, "restored", true, "")
		if !errors.Is(err, ErrPersonalRepositoryCreation) {
			t.Fatalf("expected personal account setup instructions, got %v", err)
		}
	}
}
