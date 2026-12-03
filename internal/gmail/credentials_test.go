package gmail

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// flatCredentialsJSON is a pre-authorized credentials file with dummy
// placeholders; never use real secret values in tests.
const flatCredentialsJSON = `{"client_id": "id", "client_secret": "secret", "refresh_token": "rt"}`

// writeCredentials stores content as credentials.json in a fresh temp dir and
// returns its path.
func writeCredentials(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}
	return path
}

// TestLoadCredentialsDetectsFlatShape covers the pre-authorized layout: a root
// object with client_id, client_secret and refresh_token and no Google
// wrapper is detected as flat and decodes to those three values.
func TestLoadCredentialsDetectsFlatShape(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)

	data, shape, err := loadCredentials(path)
	if err != nil {
		t.Fatalf("loadCredentials() error = %v, want nil", err)
	}
	if shape != shapeFlat {
		t.Fatalf("shape = %v, want shapeFlat", shape)
	}

	clientID, clientSecret, refreshToken, err := loadFlatCredentials(path, data)
	if err != nil {
		t.Fatalf("loadFlatCredentials() error = %v, want nil", err)
	}
	if clientID != "id" || clientSecret != "secret" || refreshToken != "rt" {
		t.Fatalf("loadFlatCredentials() = (%q, %q, %q), want (%q, %q, %q)",
			clientID, clientSecret, refreshToken, "id", "secret", "rt")
	}
}

// TestLoadFlatCredentialsRequiresFields covers the validation of the flat
// layout: each of the three fields is required, and the error names the
// missing one.
func TestLoadFlatCredentialsRequiresFields(t *testing.T) {
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "missing client id",
			content: `{"client_secret": "secret", "refresh_token": "rt"}`,
			wantErr: "client_id",
		},
		{
			name:    "missing client secret",
			content: `{"client_id": "id", "refresh_token": "rt"}`,
			wantErr: "client_secret",
		},
		{
			name:    "missing refresh token",
			content: `{"client_id": "id", "client_secret": "secret"}`,
			wantErr: "refresh_token",
		},
		{
			name:    "empty refresh token",
			content: `{"client_id": "id", "client_secret": "secret", "refresh_token": ""}`,
			wantErr: "refresh_token",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeCredentials(t, tt.content)
			data, shape, err := loadCredentials(path)
			if err != nil {
				t.Fatalf("loadCredentials() error = %v, want nil", err)
			}
			if shape != shapeFlat {
				t.Fatalf("shape = %v, want shapeFlat", shape)
			}

			clientID, clientSecret, refreshToken, err := loadFlatCredentials(path, data)
			if err == nil {
				t.Fatalf("loadFlatCredentials() error = nil, want an error naming %s", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %q, want it to name %s", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), path) {
				t.Fatalf("error = %q, want it to name %s", err, path)
			}
			if clientID != "" || clientSecret != "" || refreshToken != "" {
				t.Fatalf("loadFlatCredentials() = (%q, %q, %q), want empty values on error",
					clientID, clientSecret, refreshToken)
			}
		})
	}
}

// roundTripFunc adapts a function to http.RoundTripper so tests can answer
// requests without a network.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestFlatClientRefreshesWithoutScopes covers the authorized client of the flat
// layout: the first API call refreshes an access token from the refresh token
// without asking for a narrower scope, and the returned token authorizes the
// Gmail request.
func TestFlatClientRefreshesWithoutScopes(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)

	var mu sync.Mutex
	var form url.Values
	var tokenURL, authorization string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()

		if r.URL.String() == google.Endpoint.TokenURL {
			tokenURL = r.URL.String()
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read token request body: %v", err)
			}
			if form, err = url.ParseQuery(string(body)); err != nil {
				t.Errorf("parse token request body: %v", err)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"access_token": "at", "token_type": "Bearer", "expires_in": 3600}`)),
				Request:    r,
			}, nil
		}

		authorization = r.Header.Get("Authorization")
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Request:    r,
		}, nil
	})
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: transport})

	client, err := flatClient(ctx, path, []byte(flatCredentialsJSON))
	if err != nil {
		t.Fatalf("flatClient() error = %v, want nil", err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://gmail.googleapis.com/gmail/v1/users/me/profile", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do() error = %v, want nil", err)
	}
	defer resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()
	if tokenURL != google.Endpoint.TokenURL {
		t.Errorf("token request URL = %q, want %q", tokenURL, google.Endpoint.TokenURL)
	}
	if got := form.Get("grant_type"); got != "refresh_token" {
		t.Errorf("grant_type = %q, want %q", got, "refresh_token")
	}
	if got := form.Get("refresh_token"); got != "rt" {
		t.Errorf("refresh_token = %q, want %q", got, "rt")
	}
	if got, ok := form["scope"]; ok {
		t.Errorf("refresh request scopes = %v, want none", got)
	}
	if got, want := authorization, "Bearer at"; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
}

// TestLoadCredentialsDetectsGoogleShapes covers the unchanged Google desktop
// layout: both the "installed" and the "web" wrapper are still recognized and
// still parsed by the same OAuth2 config loader.
func TestLoadCredentialsDetectsGoogleShapes(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{
			name: "installed wrapper",
			content: `{"installed": {
				"client_id": "id",
				"client_secret": "secret",
				"auth_uri": "https://accounts.google.com/o/oauth2/auth",
				"token_uri": "https://oauth2.googleapis.com/token",
				"redirect_uris": ["http://localhost"]
			}}`,
		},
		{
			name: "web wrapper",
			content: `{"web": {
				"client_id": "id",
				"client_secret": "secret",
				"auth_uri": "https://accounts.google.com/o/oauth2/auth",
				"token_uri": "https://oauth2.googleapis.com/token",
				"redirect_uris": ["http://localhost"]
			}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeCredentials(t, tt.content)

			data, shape, err := loadCredentials(path)
			if err != nil {
				t.Fatalf("loadCredentials() error = %v, want nil", err)
			}
			if shape != shapeGoogle {
				t.Fatalf("shape = %v, want shapeGoogle", shape)
			}

			cfg, err := loadOAuthConfig(path, data)
			if err != nil {
				t.Fatalf("loadOAuthConfig() error = %v, want nil", err)
			}
			if cfg.ClientID != "id" || cfg.ClientSecret != "secret" {
				t.Fatalf("loadOAuthConfig() client = (%q, %q), want (%q, %q)",
					cfg.ClientID, cfg.ClientSecret, "id", "secret")
			}
			if len(cfg.Scopes) != 1 || cfg.Scopes[0] != Scope {
				t.Fatalf("loadOAuthConfig() scopes = %v, want [%s]", cfg.Scopes, Scope)
			}
		})
	}
}
