package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDefaultProfileEnforcesProd(t *testing.T) {
	store := DefaultStore()
	cfg, err := store.Resolve("")
	if err != nil {
		t.Fatalf("resolve default: %v", err)
	}
	if cfg.Profile != DefaultProfile {
		t.Errorf("profile = %q, want %q", cfg.Profile, DefaultProfile)
	}
	if cfg.API.BaseURL != defaultAPIBaseURL {
		t.Errorf("base url = %q, want %q", cfg.API.BaseURL, defaultAPIBaseURL)
	}
	if cfg.FrontendURL != defaultFrontendURL {
		t.Errorf("frontend url = %q, want %q", cfg.FrontendURL, defaultFrontendURL)
	}
}

func TestResolveCustomProfileOverridesBaseURL(t *testing.T) {
	store := DefaultStore()
	store.Profiles["staging"] = Profile{APIBaseURL: "https://staging.example.com"}
	store.CurrentProfile = "staging"

	cfg, err := store.Resolve("")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if cfg.API.BaseURL != "https://staging.example.com" {
		t.Errorf("base url = %q, want override", cfg.API.BaseURL)
	}
	// Frontend falls back to the default when the profile omits it.
	if cfg.FrontendURL != defaultFrontendURL {
		t.Errorf("frontend url = %q, want default fallback", cfg.FrontendURL)
	}
	if cfg.API.Timeout != defaultTimeout {
		t.Errorf("timeout = %v, want default", cfg.API.Timeout)
	}
}

func TestResolveOverrideArgumentWins(t *testing.T) {
	store := DefaultStore()
	store.Profiles["staging"] = Profile{APIBaseURL: "https://staging.example.com"}
	store.CurrentProfile = "staging"

	cfg, err := store.Resolve(DefaultProfile)
	if err != nil {
		t.Fatalf("resolve override: %v", err)
	}
	if cfg.API.BaseURL != defaultAPIBaseURL {
		t.Errorf("override to default should enforce prod, got %q", cfg.API.BaseURL)
	}
}

func TestResolveUnknownProfileErrors(t *testing.T) {
	store := DefaultStore()
	if _, err := store.Resolve("nope"); err == nil {
		t.Fatal("expected error for unknown profile")
	}
}

func TestNormalizeResetsAMissingCurrentProfile(t *testing.T) {
	store := Store{
		CurrentProfile: "ghost", // references a non-existent profile
		Profiles:       map[string]Profile{},
	}
	store.normalize()
	if store.CurrentProfile != "" {
		t.Errorf("current profile = %q, want reset to default", store.CurrentProfile)
	}
}

func TestAConfigFileFromBeforeProfilesStillLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	old := "api:\n  base_url: https://old.example.com\n  timeout: 30s\ndefaults:\n  output_format: json\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	store, _, err := LoadStoreFrom(path)
	if err != nil || len(store.Profiles) != 0 || store.Defaults.OutputFormat != "json" {
		t.Errorf("store %+v, err %v", store, err)
	}
}

func TestIsReservedProfileName(t *testing.T) {
	for _, name := range []string{"", DefaultProfile} {
		if !IsReservedProfileName(name) {
			t.Errorf("%q should be reserved", name)
		}
	}
	if IsReservedProfileName("staging") {
		t.Error("staging should not be reserved")
	}
}

func TestBuiltinOAuthForDevAPI(t *testing.T) {
	store := DefaultStore()
	store.Profiles["dev"] = Profile{APIBaseURL: "https://ApiDev.echopoint.dev/"}
	cfg, err := store.Resolve("dev")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OAuth.Enabled() || cfg.OAuth.Issuer != "https://blessed-cobra-90.clerk.accounts.dev" ||
		cfg.OAuth.ClientID != "l6FPYrmcg3X8lCVJ" {
		t.Fatalf("dev API should map to the dev issuer, got %+v", cfg.OAuth)
	}
}

func TestDefaultProfileUsesProductionOAuth(t *testing.T) {
	store := DefaultStore()
	cfg, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OAuth.Enabled() || cfg.OAuth.Issuer != "https://clerk.echopoint.dev" ||
		cfg.OAuth.ClientID != "K4rWr6Ns5NCFHqat" {
		t.Fatalf("the default profile should map to the production issuer, got %+v", cfg.OAuth)
	}
}

func TestUnknownAPIHasNoOAuth(t *testing.T) {
	store := DefaultStore()
	store.Profiles["other"] = Profile{APIBaseURL: "https://api.example.com"}
	cfg, err := store.Resolve("other")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OAuth.Enabled() {
		t.Fatalf("an API outside the built-in table has no OAuth, got %+v", cfg.OAuth)
	}
}

func TestProfileOAuthOverridesTableAndNeedsBothFields(t *testing.T) {
	store := DefaultStore()
	store.Profiles["dev"] = Profile{
		APIBaseURL: "https://apidev.echopoint.dev", OAuthIssuer: "https://issuer.example", OAuthClientID: "mine",
	}
	cfg, err := store.Resolve("dev")
	if err != nil || cfg.OAuth.Issuer != "https://issuer.example" || cfg.OAuth.ClientID != "mine" {
		t.Fatalf("profile must win: %+v %v", cfg.OAuth, err)
	}
	// An explicit profile setting survives an API URL override.
	cfg.OverrideAPIBaseURL("https://other.example")
	if cfg.OAuth.ClientID != "mine" {
		t.Errorf("override dropped profile OAuth: %+v", cfg.OAuth)
	}

	store.Profiles["half"] = Profile{APIBaseURL: "https://x.example", OAuthIssuer: "https://issuer.example"}
	if _, err := store.Resolve("half"); err == nil {
		t.Error("issuer without client id must be rejected")
	}
}

func TestOverrideAPIBaseURLFollowsTable(t *testing.T) {
	store := DefaultStore()
	cfg, _ := store.Resolve("")
	cfg.OverrideAPIBaseURL("https://apidev.echopoint.dev")
	if !cfg.OAuth.Enabled() {
		t.Error("ECHOPOINT_API_URL for the dev API should enable OAuth")
	}
	cfg.OverrideAPIBaseURL("https://api.example.com")
	if cfg.OAuth.Enabled() {
		t.Error("an API outside the table must not have OAuth")
	}
	cfg.OverrideAPIBaseURL("https://api.echopoint.dev")
	if cfg.OAuth.Issuer != "https://clerk.echopoint.dev" {
		t.Errorf("ECHOPOINT_API_URL for production should use the production issuer, got %+v", cfg.OAuth)
	}
}
