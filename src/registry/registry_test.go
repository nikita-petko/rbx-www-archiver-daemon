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
	if !site.ShouldSkipSourceMapURL("https://internal-assets.rbxcdn.com/a.js.map") ||
		site.ShouldSkipSourceMapURL("https://js.rbxcdn.com/a.js.map") {
		t.Fatal("production source-map skip hosts are not configured as expected")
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
		{"giftcards-us", "/giftcards-us", "giftCardsLanding", both},
		{"supported-browsers", "/supported-browsers", "", both},
		{"request-error", "/request-error", "", both},
		{"support", "/support", "Support", both},
		{"community-search", "/search/communities", "GroupSearch", both},
		{"game-detail", "/games/5889263700", "GameDetail", both},
		{"group-details", "/communities/10729105", "GroupDetails", both},
		{"user-profile", "/users/158190828/profile", "Profile", both},
		{"user-favorites", "/users/158190828/favorites", "Favorites", both},
		{"user-friends", "/users/158190828/friends", "Friends", both},
		{"user-inventory", "/users/158190828/inventory", "Inventory", both},
		{"event-details", "/events/4211951257207833172", "VirtualEventDetails", both},
		{"catalog-item", "/catalog/7553857867", "CatalogItem", both},
		{"badge", "/badges/161777346211753", "badge", both},
		{"discover-search", "/discover?keyword=Test", "Games", both},
		{"sitemap", "/sitemap", "Sitemap", both},
		{"redeem", "/redeem", "RedeemGiftCard", both},
		{"user-search", "/search/users", "PlayerSearch", both},
		{"roblox-badges", "/info/roblox-badges", "", both},
		{"illegal-content-reporting", "/illegal-content-reporting", "", both},
		{"bundle-detail", "/bundles/591", "BundleDetail", both},
		{"forgot-credentials", "/login/forgot-password-or-username", "ForgotCredentials", both},
		{"challenge-cdn-hybrid", "/challenge/cdn/hybrid", "", both},
		{"developer-product", "/developer-product/47545/product/45124061", "", both},
		{"report-abuse", "/report-abuse", "Abuse Report Platform", auth},
		{"community-create", "/communities/create", "Create Community", auth},
		{"game-pass", "/game-pass/58000", "", auth},
		{"sponsorships-list", "/sponsorships/list", "NativeAdLists", auth},
		{"private-server-configure", "/private-server/configure/527154577", "ConfigurePrivateServer", auth},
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
	targets = append(targets, target{"spotlight-horror", "/spotlight/horror", "SduiLandingPage_horror", both})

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
			if name, ok := site.ExpectedControlPageName(page); ok != (target.name != "") || name != target.name {
				t.Errorf("ExpectedControlPageName(%q, %q) = %q, %t; want %q", target.key, profile, name, ok, target.name)
			}
			expectedStatus := 200
			if target.key == "request-error" {
				expectedStatus = 500
			}
			if page.ExpectedStatusCode != expectedStatus {
				t.Errorf("ExpectedStatusCode(%q, %q) = %d; want %d", target.key, profile, page.ExpectedStatusCode, expectedStatus)
			}
		}
		if len(target.profiles) == 1 {
			other := Authenticated
			if target.profiles[0] == Authenticated {
				other = Unauthenticated
			}
			if _, err := site.FindPage(target.key, other); err == nil {
				t.Errorf("FindPage(%q, %q) unexpectedly succeeded", target.key, other)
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
		site.AllowsPageURL("https://www.sitetest3.robloxlabs.com/") {
		t.Error("staging and development page hosts should not be allowlisted in production")
	}
	for _, host := range []string{"www.roblox.com", "js.rbxcdn.com", "jsak.rbxcdn.com", "css.rbxcdn.com", "sourcemaps.rbxcdn.com", "other.rbxcdn.com", "cdn.example.test"} {
		if !site.AllowsAssetURL("https://" + host + "/asset") {
			t.Errorf("asset host %q should be allowed", host)
		}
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
		Pages: []PageDefinition{
			{Key: "both", URL: "https://example.com/both", Profiles: []string{Unauthenticated, Authenticated}},
			{Key: "auth", URL: "https://example.com/auth", Profiles: []string{Authenticated}},
			{Key: "disabled", URL: "https://example.com/disabled", Profiles: []string{Unauthenticated}, Enabled: &disabled},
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
		Pages: []PageDefinition{{
			Key:      "home",
			URL:      "/home",
			Profiles: []string{Unauthenticated},
		}},
	}
	pageNames := PageNameMap{Entries: []PageNameEntry{{
		URL:                     "/home",
		Profiles:                []string{Unauthenticated},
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

func TestSkipSourceMapHosts(t *testing.T) {
	site, err := New(Definition{
		AllowedAssetDomains: []string{"*"},
		SkipSourceMapHosts:  []string{"internal-assets.rbxcdn.com", "*.blocked.example.test"},
	}, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		url  string
		want bool
	}{
		{"https://internal-assets.rbxcdn.com/app.js.map", true},
		{"https://INTERNAL-ASSETS.RBXCDN.COM./app.js.map", true},
		{"https://chunks.blocked.example.test/app.js.map", true},
		{"https://blocked.example.test/app.js.map", false},
		{"https://js.rbxcdn.com/app.js.map", false},
		{"data:application/json;base64,e30=", false},
	} {
		if got := site.ShouldSkipSourceMapURL(test.url); got != test.want {
			t.Errorf("ShouldSkipSourceMapURL(%q) = %t; want %t", test.url, got, test.want)
		}
	}
	if _, err := New(Definition{SkipSourceMapHosts: []string{"https://internal-assets.rbxcdn.com"}}, PageNameMap{}); err == nil {
		t.Error("New() accepted a URL instead of a source-map hostname")
	}
}

func TestWildcardDomainAllowlists(t *testing.T) {
	site, err := New(Definition{
		PageBaseURL:         "https://www.example.test",
		AllowedPageDomains:  []string{"*.Example.TEST."},
		AllowedAssetDomains: []string{"*.rbxcdn.com", "exact.example.test"},
		SourceMapHostMappings: []SourceMapHostMapping{
			{From: "sourcemaps.rbxcdn.com", To: "js.rbxcdn.com"},
		},
		Pages: []PageDefinition{{Key: "home", URL: "/", Profiles: []string{Unauthenticated}}},
	}, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		url  string
		want bool
	}{
		{"https://js.rbxcdn.com/app.js", true},
		{"https://nested.js.RBXCDN.com./app.js", true},
		{"https://exact.example.test/app.js", true},
		{"https://rbxcdn.com/app.js", false},
		{"https://evilrbxcdn.com/app.js", false},
		{"https://js.rbxcdn.com.evil.test/app.js", false},
		{"https://user@js.rbxcdn.com/app.js", false},
		{"https://js.rbxcdn.com/app.js#fragment", false},
	} {
		if got := site.AllowsAssetURL(test.url); got != test.want {
			t.Errorf("AllowsAssetURL(%q) = %t; want %t", test.url, got, test.want)
		}
	}
	if !site.AllowsPageURL("https://a.b.example.test/") || site.AllowsPageURL("https://example.test/") {
		t.Error("page wildcard should match subdomains but not the apex")
	}
	mapped, err := site.SourceMapRetrievalURL("https://sourcemaps.rbxcdn.com/app.map")
	if err != nil || mapped != "https://js.rbxcdn.com/app.map" {
		t.Fatalf("wildcard source-map mapping = %q, %v", mapped, err)
	}
}

func TestAnyHostWildcard(t *testing.T) {
	site, err := New(Definition{
		AllowedPageDomains:  []string{"www.example.test"},
		AllowedAssetDomains: []string{"*"},
		SourceMapHostMappings: []SourceMapHostMapping{
			{From: "old.example.test", To: "new.example.test"},
		},
	}, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		url  string
		want bool
	}{
		{"https://cdn.other.test/app.js", true},
		{"http://127.0.0.1/app.js", true},
		{"http://[::1]/app.js", true},
		{"ftp://cdn.other.test/app.js", false},
		{"https://user@cdn.other.test/app.js", false},
		{"https://cdn.other.test/app.js#fragment", false},
		{"https://host_with_underscore/app.js", true},
	} {
		if got := site.AllowsAssetURL(test.url); got != test.want {
			t.Errorf("AllowsAssetURL(%q) = %t; want %t", test.url, got, test.want)
		}
	}
	if site.AllowsPageURL("https://cdn.other.test/") {
		t.Error("asset wildcard must not broaden the page allowlist")
	}
	mapped, err := site.SourceMapRetrievalURL("https://old.example.test/app.map")
	if err != nil || mapped != "https://new.example.test/app.map" {
		t.Fatalf("any-host source-map mapping = %q, %v", mapped, err)
	}
}

func TestRejectsInvalidDomainWildcards(t *testing.T) {
	for _, pattern := range []string{"", "*. ", "*.", "*.*.example.test", "foo.*.example.test", "*example.test", "https://*.example.test", "*.127.0.0.1"} {
		if _, err := New(Definition{AllowedAssetDomains: []string{pattern}}, PageNameMap{}); err == nil {
			t.Errorf("New() accepted invalid wildcard %q", pattern)
		}
	}
	if _, err := New(Definition{AllowedAssetDomains: []string{"*.Example.test", "*.example.test."}}, PageNameMap{}); err == nil {
		t.Error("New() accepted duplicate normalized wildcard patterns")
	}
}

func TestNewRejectsInvalidRegistryRelationships(t *testing.T) {
	base := Definition{
		AllowedPageDomains:  []string{"www.roblox.com"},
		AllowedAssetDomains: []string{"www.roblox.com"},
		Pages: []PageDefinition{{
			Key:      "home",
			URL:      "https://www.roblox.com/home",
			Profiles: []string{Unauthenticated},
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
			definition: Definition{Pages: []PageDefinition{{Key: "home", URL: "https://evil.test/", Profiles: []string{Unauthenticated}}}},
			wantErr:    "page-domain allowlist",
		},
		{
			name: "invalid profile",
			definition: Definition{
				AllowedPageDomains: base.AllowedPageDomains,
				Pages:              []PageDefinition{{Key: "home", URL: "https://www.roblox.com/", Profiles: []string{"admin"}}},
			},
			wantErr: "invalid access profile",
		},
		{
			name: "missing profiles",
			definition: Definition{
				AllowedPageDomains: base.AllowedPageDomains,
				Pages:              []PageDefinition{{Key: "home", URL: "https://www.roblox.com/"}},
			},
			wantErr: "at least one profile",
		},
		{
			name: "duplicate profiles",
			definition: Definition{
				AllowedPageDomains: base.AllowedPageDomains,
				Pages:              []PageDefinition{{Key: "home", URL: "https://www.roblox.com/", Profiles: []string{Unauthenticated, Unauthenticated}}},
			},
			wantErr: "duplicate profile",
		},
		{
			name: "duplicate URL and profile",
			definition: Definition{
				AllowedPageDomains: base.AllowedPageDomains,
				Pages: []PageDefinition{
					{Key: "first", URL: "https://www.roblox.com/", Profiles: []string{Unauthenticated, Authenticated}},
					{Key: "second", URL: "https://www.roblox.com/", Profiles: []string{Authenticated}},
				},
			},
			wantErr: "same URL and access profile",
		},
		{
			name:       "name map does not match route",
			definition: base,
			pageNames:  PageNameMap{Entries: []PageNameEntry{{URL: "/other", Profiles: []string{Unauthenticated}, ExpectedControlPageName: "Home"}}},
			wantErr:    "does not match a configured page",
		},
		{
			name:       "name map includes unconfigured profile",
			definition: base,
			pageNames: PageNameMap{Entries: []PageNameEntry{{
				URL: "https://www.roblox.com/home", Profiles: []string{Unauthenticated, Authenticated}, ExpectedControlPageName: "Home",
			}}},
			wantErr: "does not match a configured page",
		},
		{
			name: "duplicate page key",
			definition: Definition{
				AllowedPageDomains:  base.AllowedPageDomains,
				AllowedAssetDomains: base.AllowedAssetDomains,
				Pages: []PageDefinition{
					{Key: "home", URL: "https://www.roblox.com/home", Profiles: []string{Unauthenticated}},
					{Key: "home", URL: "https://www.roblox.com/other", Profiles: []string{Authenticated}},
				},
			},
			wantErr: "duplicate page key",
		},
		{
			name: "conflicting expected names",
			definition: Definition{
				AllowedPageDomains:  base.AllowedPageDomains,
				AllowedAssetDomains: base.AllowedAssetDomains,
				Pages: []PageDefinition{{
					Key:                     "home",
					URL:                     "https://www.roblox.com/home",
					Profiles:                []string{Unauthenticated},
					ExpectedControlPageName: "Home",
				}},
			},
			pageNames: PageNameMap{Entries: []PageNameEntry{{
				URL:                     "https://www.roblox.com/home",
				Profiles:                []string{Unauthenticated},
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

func TestExpectedStatusCodeDefaultsToOKAndRejectsInvalidValues(t *testing.T) {
	definition := Definition{
		AllowedPageDomains:  []string{"www.roblox.com"},
		AllowedAssetDomains: []string{"www.roblox.com"},
		Pages: []PageDefinition{{
			Key: "home", URL: "https://www.roblox.com/home", Profiles: []string{Unauthenticated},
		}},
	}
	site, err := New(definition, PageNameMap{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := site.FindPage("home", Unauthenticated)
	if err != nil {
		t.Fatal(err)
	}
	if page.ExpectedStatusCode != 200 {
		t.Fatalf("default expected status = %d; want 200", page.ExpectedStatusCode)
	}
	for _, status := range []int{199, 600} {
		definition.Pages[0].ExpectedStatusCode = status
		if _, err := New(definition, PageNameMap{}); err == nil || !strings.Contains(err.Error(), "invalid expected status code") {
			t.Errorf("New() with expected status %d returned %v; want validation error", status, err)
		}
	}
}

func TestSamePageKeyCanUseSeparateAccessProfiles(t *testing.T) {
	definition := Definition{
		AllowedPageDomains:  []string{"www.roblox.com"},
		AllowedAssetDomains: []string{"www.roblox.com"},
		Pages: []PageDefinition{
			{Key: "home", URL: "https://www.roblox.com/home", Profiles: []string{Unauthenticated, Authenticated}},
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

func TestLoadExpandsPageProfiles(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "pages.json")
	pageNamesPath := filepath.Join(dir, "names.json")
	definition := `{"page_base_url":"https://example.com","allowed_page_domains":["example.com"],
		"pages":[{"key":"home","url":"/","profiles":["unauthenticated","authenticated"],
		"locale":"en-US","archive_misc_assets":true,"note":"shared"}]}`
	names := `{"entries":[
		{"url":"/","profiles":["unauthenticated"],"expected_control_page_name":"Landing"},
		{"url":"/","profiles":["authenticated"],"expected_control_page_name":"Home"}]}`
	if err := os.WriteFile(registryPath, []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pageNamesPath, []byte(names), 0600); err != nil {
		t.Fatal(err)
	}
	site, err := Load(registryPath, pageNamesPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(site.Pages()) != 2 {
		t.Fatalf("page/profile runs = %d; want 2", len(site.Pages()))
	}
	for profile, expected := range map[string]string{Unauthenticated: "Landing", Authenticated: "Home"} {
		page, err := site.FindPage("home", profile)
		if err != nil {
			t.Fatal(err)
		}
		if page.Locale != "en-US" || !page.ArchiveMiscAssets || page.Note != "shared" {
			t.Errorf("shared settings for %s = %#v", profile, page)
		}
		if name, ok := site.ExpectedControlPageName(page); !ok || name != expected {
			t.Errorf("expected name for %s = %q, %t; want %q", profile, name, ok, expected)
		}
	}
}

func TestPageNameProfilesValidation(t *testing.T) {
	definition := Definition{
		AllowedPageDomains: []string{"example.com"},
		Pages: []PageDefinition{{
			Key: "home", URL: "https://example.com/", Profiles: []string{Unauthenticated, Authenticated},
		}},
	}
	entry := func(profiles ...string) PageNameEntry {
		return PageNameEntry{URL: "https://example.com/", Profiles: profiles, ExpectedControlPageName: "Home"}
	}
	tests := []struct {
		name    string
		entries []PageNameEntry
		wantErr string
	}{
		{"missing", []PageNameEntry{entry()}, "at least one profile"},
		{"invalid", []PageNameEntry{entry("admin")}, "invalid access profile"},
		{"duplicate in entry", []PageNameEntry{entry(Unauthenticated, Unauthenticated)}, "duplicate page-name map entry"},
		{"overlap across entries", []PageNameEntry{entry(Unauthenticated, Authenticated), entry(Authenticated)}, "duplicate page-name map entry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(definition, PageNameMap{Entries: tt.entries})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("New() error = %v; want %q", err, tt.wantErr)
			}
		})
	}
	site, err := New(definition, PageNameMap{Entries: []PageNameEntry{entry(Unauthenticated, Authenticated)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{Unauthenticated, Authenticated} {
		page, err := site.FindPage("home", profile)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := site.ExpectedControlPageName(page); !ok || name != "Home" {
			t.Errorf("name for %s = %q, %t; want Home", profile, name, ok)
		}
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

func TestLoadRejectsLegacyAccessProfile(t *testing.T) {
	dir := t.TempDir()
	registryPath := filepath.Join(dir, "pages.json")
	pageNamesPath := filepath.Join(dir, "names.json")
	if err := os.WriteFile(registryPath, []byte(`{"pages":[{"key":"home","url":"/","access_profile":"unauthenticated"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pageNamesPath, []byte(`{"entries":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(registryPath, pageNamesPath); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Load() error = %v; want unknown-field error", err)
	}
	if err := os.WriteFile(registryPath, []byte(`{"pages":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pageNamesPath, []byte(`{"entries":[{"url":"/","access_profile":"unauthenticated","expected_control_page_name":"Home"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(registryPath, pageNamesPath); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Load() page-name map error = %v; want unknown-field error", err)
	}
}
