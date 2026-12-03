package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestHasScope(t *testing.T) {
	tests := []struct {
		name   string
		scopes []string
		want   string
		expect bool
	}{
		{name: "present", scopes: []string{"a", "b", "c"}, want: "b", expect: true},
		{name: "absent", scopes: []string{"a", "b"}, want: "z", expect: false},
		{name: "empty list", scopes: nil, want: "a", expect: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasScope(tt.scopes, tt.want); got != tt.expect {
				t.Fatalf("hasScope(%v, %q) = %v, want %v", tt.scopes, tt.want, got, tt.expect)
			}
		})
	}
}

func withScopeExtra(scope string) *oauth2.Token {
	return (&oauth2.Token{}).WithExtra(map[string]any{"scope": scope})
}

func TestTokenScopes(t *testing.T) {
	tests := []struct {
		name string
		tok  *oauth2.Token
		want []string
	}{
		{name: "nil token", tok: nil, want: nil},
		{name: "no extra scope", tok: &oauth2.Token{}, want: nil},
		{name: "scope present", tok: withScopeExtra("a b c"), want: []string{"a", "b", "c"}},
		{name: "empty scope string", tok: withScopeExtra(""), want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tokenScopes(tt.tok)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("tokenScopes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFetchTokenInfo(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantScopes []string
		wantErr    bool
	}{
		{
			name: "success",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"scope": "a b c"})
			},
			wantScopes: []string{"a", "b", "c"},
		},
		{
			name: "non-200 status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
			},
			wantErr: true,
		},
		{
			name: "missing scope field",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"foo": "bar"})
			},
			wantErr: true,
		},
		{
			name: "invalid json body",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("not json"))
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()

			orig := tokenInfoURL
			tokenInfoURL = srv.URL
			t.Cleanup(func() { tokenInfoURL = orig })

			got, err := fetchTokenInfo(t.Context(), "fake-token")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("fetchTokenInfo() error = nil, want error (got %v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("fetchTokenInfo() unexpected error: %v", err)
			}
			if !slices.Equal(got, tt.wantScopes) {
				t.Fatalf("fetchTokenInfo() = %v, want %v", got, tt.wantScopes)
			}
		})
	}
}

func TestManagerExpiresOnInvalidGrant(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantStatus string
	}{
		{"refresh token rejected", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`, "disconnected"},
		{"token endpoint down", http.StatusInternalServerError, `{"error":"server_error"}`, "connected"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer srv.Close()

			tokenPath := filepath.Join(t.TempDir(), "token.json")
			stale := &oauth2.Token{AccessToken: "old", RefreshToken: "refresh", Expiry: time.Now().Add(-time.Hour)}
			if err := SaveToken(tokenPath, stale, "you@example.com"); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(Credentials{ClientID: "id", ClientSecret: "secret"}, tokenPath)
			if err != nil {
				t.Fatal(err)
			}
			m.config.Endpoint.TokenURL = srv.URL

			client, err := m.HTTPClient(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Get(srv.URL); err == nil {
				t.Fatal("expected request to fail on token refresh")
			}
			if got, _ := m.Status(); got != tt.wantStatus {
				t.Fatalf("status = %q, want %q", got, tt.wantStatus)
			}
			_, err = m.HTTPClient(context.Background())
			if wantErr := tt.wantStatus == "disconnected"; (err != nil) != wantErr {
				t.Fatalf("HTTPClient err = %v, want error: %v", err, wantErr)
			}
		})
	}
}
