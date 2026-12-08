package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProductionConfiguration(t *testing.T) {
	site, err := Load("../../config/page-registry.json", "../../config/path-page-names.json")
	if err != nil {
		t.Fatal(err)
	}

	type target struct {
		key, route, name string
		profiles         []string
	}
	both := []string{Unauthenticated, Authenticated}
	auth := []string{Authenticated}
	targets := []target{
		{"landing", "/", "Landing", []string{Unauthenticated}},
		{"login", "/login", "Login", both},
		{"newlogin", "/newlogin", "Login", both},
		{"create-account", "/CreateAccount", "CreateAccount", both},
		{"charts", "/charts", "GameCarousel", both},
		{"catalog", "/catalog", "Catalog", both},
		{"robux", "/upgrades/robux", "Robux", both},
		{"gift-robux", "/gift-robux", "GiftingProducts", both},
		{"shop-gift-cards", "/shopgiftcards", "ShopGiftCards", both},
		{"support", "/support", "Support", both},
		{"community-search", "/search/communities", "GroupSearch", both},
		{"home", "/home", "Home", auth},
		{"plus", "/plus", "RobloxSubscription", auth},
		{"edit-user-profile", "/users/profile/edit", "EditUserProfile", auth},
		{"avatar", "/my/avatar", "Avatar", auth},
		{"messages", "/my/messages", "Messages", auth},
		{"trades", "/trades", "Trades", auth},
		{"cross-device-login-confirm-code", "/crossdevicelogin/ConfirmCode", "CrossDeviceLoginConfirmCode", auth},
		{"help-safety", "/help-safety", "SafetySupportPage", auth},
		{"safety-dashboard", "/safety-dashboard", "SafetyDashboard", auth},
		{"support-center", "/support-center", "SupportCenter", auth},
		{"settings", "/my/account", "Settings", auth},
		{"transactions", "/transactions", "Transactions", auth},
		{"group-configure", "/communities/configure", "GroupConfigure", auth},
		{"own-profile", "/users/profile", "Profile", auth},
		{"own-friends", "/users/friends", "Friends", auth},
		{"own-inventory", "/users/inventory", "Inventory", auth},
	}
	for _, name := range []string{
		"horror", "sports", "roleplaying-games", "first-person-shooters",
		"shooter", "puzzle", "adventure", "strategy", "survival", "simulation",
		"social", "education", "obby-platformer", "action", "party-casual", "roleplay-avatar-sim",
	} {
		targets = append(targets, target{"spotlight-" + name, "/spotlight/" + name, "SduiLandingPage_" + name, both})
	}

	wantCount := 0
	for _, target := range targets {
		for _, profile := range target.profiles {
			wantCount++
			page, err := site.FindPage(target.key, profile)
			if err != nil {
				t.Errorf("FindPage(%q, %q): %v", target.key, profile, err)
				continue
			}
			resolved, err := site.PageURL(page)
			if err != nil || resolved != "https://www.roblox.com"+target.route {
				t.Errorf("PageURL(%q, %q) = %q, %v; want production route %q", target.key, profile, resolved, err, target.route)
			}
			if name, ok := site.ExpectedControlPageName(page); !ok || name != target.name {
				t.Errorf("ExpectedControlPageName(%q, %q) = %q, %t; want %q", target.key, profile, name, ok, target.name)
			}
		}
	}
	if len(site.Pages()) != wantCount || len(site.EnabledPages()) != wantCount {
		t.Fatalf("configured/enabled pages = %d/%d; want %d", len(site.Pages()), len(site.EnabledPages()), wantCount)
	}
	if _, err := site.FindPage("landing", Authenticated); err == nil {
		t.Error("landing should not be configured for authenticated requests")
	}
	if site.AllowsPageURL("https://www.sitetest1.robloxlabs.com/") ||
		site.AllowsAssetURL("https://www.sitetest3.robloxlabs.com/app.js") {
		t.Error("staging and development hosts should not be allowlisted in production")
	}
	for _, host := range []string{"www.roblox.com", "js.rbxcdn.com", "css.rbxcdn.com", "sourcemaps.rbxcdn.com"} {
		if !site.AllowsAssetURL("https://" + host + "/asset") {
			t.Errorf("asset host %q should be allowed", host)
		}
	}
	if site.AllowsAssetURL("https://other.rbxcdn.com/asset") {
		t.Error("unlisted CDN hosts must remain disallowed")
	}
	mapped, err := site.SourceMapRetrievalURL("https://sourcemaps.rbxcdn.com/app.js.map?version=1")
	if err != nil || mapped != "https://js.rbxcdn.com/app.js.map?version=1" {
		t.Errorf("production source-map retrieval URL = %q, %v", mapped, err)
	}
}

func TestSelectPagesExcludesDisabledAndMissingProfiles(t *testing.T) {
	disabled := false
	site, err := New(Definition{
		AllowedPageDomains: []string{"example.com"},
		Pages: []Page{
			{Key: "both", URL: "https://example.com/both", AccessProfile: Unauthenticated},
			{Key: "both", URL: "https://example.com/both", AccessProfile: Authenticated},
			{Key: "auth", URL: "https://example.com/auth", AccessProfile: Authenticated},
			{Key: "disabled", URL: "https://example.com/disabled", AccessProfile: Unauthenticated, Enabled: &disabled},
		},
	}, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	pages, err := site.SelectPages([]string{"both", "auth"}, []string{Unauthenticated, Authenticated})
	if err != nil || len(pages) != 3 {
		t.Fatalf("selected pages = %#v, %v; want three configured profiles", pages, err)
	}
	for _, key := range []string{"disabled", "missing"} {
		if _, err := site.SelectPages([]string{key}, []string{Unauthenticated}); err == nil {
			t.Errorf("selection accepted %q", key)
		}
	}
	if _, err := site.SelectPages([]string{"auth"}, []string{Unauthenticated}); err == nil {
		t.Fatal("selection accepted a key without the selected profile")
	}
}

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

func TestSourceMapHostMappings(t *testing.T) {
	definition := Definition{
		AllowedAssetDomains: []string{"sourcemaps.rbxcdn.com", "js.rbxcdn.com"},
		SourceMapHostMappings: []SourceMapHostMapping{
			{From: "sourcemaps.rbxcdn.com", To: "js.rbxcdn.com"},
		},
	}
	site, err := New(definition, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		input, want string
		wantErr     bool
	}{
		{"https://sourcemaps.rbxcdn.com/a%2Fb.map?version=a%2Fb", "https://js.rbxcdn.com/a%2Fb.map?version=a%2Fb", false},
		{"https://js.rbxcdn.com/a.map", "https://js.rbxcdn.com/a.map", false},
		{"http://sourcemaps.rbxcdn.com/a.map", "", true},
		{"https://sourcemaps.rbxcdn.com:443/a.map", "", true},
		{"https://other.rbxcdn.com/a.map", "", true},
	} {
		got, err := site.SourceMapRetrievalURL(test.input)
		if (err != nil) != test.wantErr || got != test.want {
			t.Errorf("SourceMapRetrievalURL(%q) = %q, %v; want %q, error=%t", test.input, got, err, test.want, test.wantErr)
		}
	}

	for _, mapping := range []SourceMapHostMapping{
		{From: "other.rbxcdn.com", To: "js.rbxcdn.com"},
		{From: "sourcemaps.rbxcdn.com", To: "other.rbxcdn.com"},
		{From: "sourcemaps.rbxcdn.com", To: "sourcemaps.rbxcdn.com"},
	} {
		invalid := definition
		invalid.SourceMapHostMappings = []SourceMapHostMapping{mapping}
		if _, err := New(invalid, PageNameMap{}); err == nil {
			t.Errorf("New() accepted invalid source-map mapping %#v", mapping)
		}
	}
	definition.SourceMapHostMappings = append(definition.SourceMapHostMappings, definition.SourceMapHostMappings[0])
	if _, err := New(definition, PageNameMap{}); err == nil {
		t.Error("New() accepted duplicate source-map mappings")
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
