package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewResolvesRoutesAndValidatesExactHosts(t *testing.T) {
	definition := Definition{
		PageBaseURL:         "https://www.roblox.com",
		AllowedPageDomains:  []string{"WWW.ROBLOX.COM."},
		AllowedAssetDomains: []string{"www.roblox.com", "images.example.test"},
		Pages: []Page{{
			Key:           "home",
			URL:           "/home",
			AccessProfile: Unauthenticated,
		}},
	}
	pageNames := PageNameMap{Entries: []PageNameEntry{{
		URL:                     "/home",
		AccessProfile:           Unauthenticated,
		ExpectedControlPageName: "Home",
	}}}

	got, err := New(definition, pageNames)
	if err != nil {
		t.Fatal(err)
	}

	pages := got.EnabledPages()
	if len(pages) != 1 || pages[0].Key != "home" {
		t.Fatalf("EnabledPages() = %#v; want configured page", pages)
	}
	resolvedURL, err := got.PageURL(pages[0])
	if err != nil {
		t.Fatal(err)
	}
	if resolvedURL != "https://www.roblox.com/home" {
		t.Fatalf("PageURL() = %q; want https://www.roblox.com/home", resolvedURL)
	}
	if name, ok := got.ExpectedControlPageName(pages[0]); !ok || name != "Home" {
		t.Fatalf("ExpectedControlPageName() = %q, %t; want Home, true", name, ok)
	}

	for _, test := range []struct {
		url  string
		want bool
	}{
		{"https://www.roblox.com/app.js", true},
		{"https://images.example.test/logo.png", true},
		{"https://cdn.www.roblox.com/app.js", false},
		{"https://www.roblox.com.evil.test/app.js", false},
		{"javascript://www.roblox.com/app.js", false},
		{"https://user@www.roblox.com/app.js", false},
	} {
		if got := got.AllowsAssetURL(test.url); got != test.want {
			t.Errorf("AllowsAssetURL(%q) = %t; want %t", test.url, got, test.want)
		}
	}
}

func TestNewRejectsInvalidRegistryRelationships(t *testing.T) {
	base := Definition{
		AllowedPageDomains:  []string{"www.roblox.com"},
		AllowedAssetDomains: []string{"www.roblox.com"},
		Pages: []Page{{
			Key:           "home",
			URL:           "https://www.roblox.com/home",
			AccessProfile: Unauthenticated,
		}},
	}

	tests := []struct {
		name       string
		definition Definition
		pageNames  PageNameMap
		wantErr    string
	}{
		{
			name:       "disallowed page host",
			definition: Definition{Pages: []Page{{Key: "home", URL: "https://evil.test/", AccessProfile: Unauthenticated}}},
			wantErr:    "page-domain allowlist",
		},
		{
			name: "invalid profile",
			definition: Definition{
				AllowedPageDomains: base.AllowedPageDomains,
				Pages:              []Page{{Key: "home", URL: "https://www.roblox.com/", AccessProfile: "admin"}},
			},
			wantErr: "invalid access profile",
		},
		{
			name:       "name map does not match route",
			definition: base,
			pageNames:  PageNameMap{Entries: []PageNameEntry{{URL: "/other", AccessProfile: Unauthenticated, ExpectedControlPageName: "Home"}}},
			wantErr:    "does not match a configured page",
		},
		{
			name: "duplicate page key",
			definition: Definition{
				AllowedPageDomains:  base.AllowedPageDomains,
				AllowedAssetDomains: base.AllowedAssetDomains,
				Pages: []Page{
					{Key: "home", URL: "https://www.roblox.com/home", AccessProfile: Unauthenticated},
					{Key: "home", URL: "https://www.roblox.com/other", AccessProfile: Unauthenticated},
				},
			},
			wantErr: "duplicate page key",
		},
		{
			name: "conflicting expected names",
			definition: Definition{
				AllowedPageDomains:  base.AllowedPageDomains,
				AllowedAssetDomains: base.AllowedAssetDomains,
				Pages: []Page{{
					Key:                     "home",
					URL:                     "https://www.roblox.com/home",
					AccessProfile:           Unauthenticated,
					ExpectedControlPageName: "Home",
				}},
			},
			pageNames: PageNameMap{Entries: []PageNameEntry{{
				URL:                     "https://www.roblox.com/home",
				AccessProfile:           Unauthenticated,
				ExpectedControlPageName: "Landing",
			}}},
			wantErr: "conflicting expected control-page names",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := New(test.definition, test.pageNames)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("New() error = %v; want error containing %q", err, test.wantErr)
			}
		})
	}
}

func TestPageEnabledDefaultsToTrueAndCanBeDisabled(t *testing.T) {
	if !(Page{}).IsEnabled() {
		t.Fatal("omitted enabled value should default to true")
	}
	disabled := false
	if (Page{Enabled: &disabled}).IsEnabled() {
		t.Fatal("explicitly disabled page should not be enabled")
	}
}

func TestSamePageKeyCanUseSeparateAccessProfiles(t *testing.T) {
	definition := Definition{
		AllowedPageDomains:  []string{"www.roblox.com"},
		AllowedAssetDomains: []string{"www.roblox.com"},
		Pages: []Page{
			{Key: "home", URL: "https://www.roblox.com/home", AccessProfile: Unauthenticated},
			{Key: "home", URL: "https://www.roblox.com/home", AccessProfile: Authenticated},
		},
	}
	got, err := New(definition, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := got.FindPage("home", Unauthenticated); err != nil {
		t.Fatalf("FindPage(unauthenticated) error = %v", err)
	}
	if _, err := got.FindPage("home", Authenticated); err != nil {
		t.Fatalf("FindPage(authenticated) error = %v", err)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "pages.json")
	pageNamesPath := filepath.Join(dir, "names.json")
	if err := os.WriteFile(registryPath, []byte(`{"pages":[],"unexpected":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pageNamesPath, []byte(`{"entries":[]}`), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(registryPath, pageNamesPath); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Load() error = %v; want unknown-field error", err)
	}
}
