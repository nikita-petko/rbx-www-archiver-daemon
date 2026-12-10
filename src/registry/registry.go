package registry

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
)

const (
	Unauthenticated = "unauthenticated"
	Authenticated   = "authenticated"
)

var pageKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

type Definition struct {
	PageBaseURL           string                 `json:"page_base_url,omitempty"`
	AllowedPageDomains    []string               `json:"allowed_page_domains"`
	AllowedAssetDomains   []string               `json:"allowed_asset_domains"`
	SourceMapHostMappings []SourceMapHostMapping `json:"source_map_host_mappings,omitempty"`
	SkipSourceMapHosts    []string               `json:"skip_source_map_hosts,omitempty"`
	Pages                 []PageDefinition       `json:"pages"`
}

type SourceMapHostMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type PageDefinition struct {
	Key                     string   `json:"key"`
	URL                     string   `json:"url"`
	Profiles                []string `json:"profiles"`
	ExpectedStatusCode      int      `json:"expected_status_code,omitempty"`
	ExpectedControlPageName string   `json:"expected_control_page_name,omitempty"`
	Locale                  string   `json:"locale,omitempty"`
	Enabled                 *bool    `json:"enabled,omitempty"`
	ArchiveMiscAssets       bool     `json:"archive_misc_assets,omitempty"`
	Note                    string   `json:"note,omitempty"`
}

type Page struct {
	Key                     string `json:"key"`
	URL                     string `json:"url"`
	AccessProfile           string `json:"access_profile"`
	ExpectedStatusCode      int    `json:"expected_status_code"`
	ExpectedControlPageName string `json:"expected_control_page_name,omitempty"`
	Locale                  string `json:"locale,omitempty"`
	Enabled                 *bool  `json:"enabled,omitempty"`
	ArchiveMiscAssets       bool   `json:"archive_misc_assets,omitempty"`
	Note                    string `json:"note,omitempty"`
}

func (p Page) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

type PageNameMap struct {
	Entries []PageNameEntry `json:"entries"`
}

type PageNameEntry struct {
	URL                     string   `json:"url"`
	Profiles                []string `json:"profiles"`
	ExpectedControlPageName string   `json:"expected_control_page_name"`
}

type Registry struct {
	pageBaseURL         *url.URL
	pages               []Page
	allowedPageDomains  map[string]struct{}
	allowedAssetDomains map[string]struct{}
	sourceMapHosts      map[string]string
	skipSourceMapHosts  map[string]struct{}
	expectedPageNames   map[string]string
}

func Load(definitionPath, pageNameMapPath string) (*Registry, error) {
	var definition Definition
	if err := decodeFile(definitionPath, &definition); err != nil {
		return nil, fmt.Errorf("load page registry: %w", err)
	}

	var pageNames PageNameMap
	if err := decodeFile(pageNameMapPath, &pageNames); err != nil {
		return nil, fmt.Errorf("load page-name map: %w", err)
	}

	return New(definition, pageNames)
}

func New(definition Definition, pageNames PageNameMap) (*Registry, error) {
	registry := &Registry{
		allowedPageDomains:  make(map[string]struct{}, len(definition.AllowedPageDomains)),
		allowedAssetDomains: make(map[string]struct{}, len(definition.AllowedAssetDomains)),
		sourceMapHosts:      make(map[string]string, len(definition.SourceMapHostMappings)),
		skipSourceMapHosts:  make(map[string]struct{}, len(definition.SkipSourceMapHosts)),
		expectedPageNames:   make(map[string]string, len(pageNames.Entries)),
	}

	var err error
	if registry.allowedPageDomains, err = parseDomains(definition.AllowedPageDomains); err != nil {
		return nil, fmt.Errorf("invalid page-domain allowlist: %w", err)
	}
	if registry.allowedAssetDomains, err = parseDomains(definition.AllowedAssetDomains); err != nil {
		return nil, fmt.Errorf("invalid asset-domain allowlist: %w", err)
	}
	if registry.skipSourceMapHosts, err = parseDomains(definition.SkipSourceMapHosts); err != nil {
		return nil, fmt.Errorf("invalid source-map skip hosts: %w", err)
	}
	for _, mapping := range definition.SourceMapHostMappings {
		from, err := normalizeDomain(mapping.From)
		if err != nil {
			return nil, fmt.Errorf("invalid source-map mapping source: %w", err)
		}
		to, err := normalizeDomain(mapping.To)
		if err != nil {
			return nil, fmt.Errorf("invalid source-map mapping destination: %w", err)
		}
		if !allowedDomainHost(from, registry.allowedAssetDomains) {
			return nil, fmt.Errorf("source-map mapping source %q is not in the asset-domain allowlist", from)
		}
		if !allowedDomainHost(to, registry.allowedAssetDomains) {
			return nil, fmt.Errorf("source-map mapping destination %q is not in the asset-domain allowlist", to)
		}
		if from == to {
			return nil, fmt.Errorf("source-map mapping source and destination must differ")
		}
		if _, ok := registry.sourceMapHosts[from]; ok {
			return nil, fmt.Errorf("duplicate source-map mapping for %q", from)
		}
		registry.sourceMapHosts[from] = to
	}
	if definition.PageBaseURL != "" {
		registry.pageBaseURL, err = parseBaseURL(definition.PageBaseURL, registry.allowedPageDomains)
		if err != nil {
			return nil, fmt.Errorf("invalid page base URL: %w", err)
		}
	}

	pagesByRoute := make(map[string]Page, len(definition.Pages))
	pageKeys := make(map[string]struct{}, len(definition.Pages))
	for i, configured := range definition.Pages {
		if !pageKeyPattern.MatchString(configured.Key) {
			return nil, fmt.Errorf("page %d has invalid key %q", i, configured.Key)
		}
		if _, exists := pageKeys[configured.Key]; exists {
			return nil, fmt.Errorf("duplicate page key %q", configured.Key)
		}
		pageKeys[configured.Key] = struct{}{}
		if len(configured.Profiles) == 0 {
			return nil, fmt.Errorf("page %q must specify at least one profile", configured.Key)
		}
		if err := validatePageURL(configured.URL, registry.pageBaseURL, registry.allowedPageDomains); err != nil {
			return nil, fmt.Errorf("page %q: %w", configured.Key, err)
		}
		expectedStatusCode := configured.ExpectedStatusCode
		if expectedStatusCode == 0 {
			expectedStatusCode = 200
		} else if expectedStatusCode < 200 || expectedStatusCode > 599 {
			return nil, fmt.Errorf("page %q has invalid expected status code %d; must be between 200 and 599", configured.Key, expectedStatusCode)
		}
		seenProfiles := make(map[string]struct{}, len(configured.Profiles))
		for _, profile := range configured.Profiles {
			if err := validateAccessProfile(profile); err != nil {
				return nil, fmt.Errorf("page %q: %w", configured.Key, err)
			}
			if _, exists := seenProfiles[profile]; exists {
				return nil, fmt.Errorf("page %q has duplicate profile %q", configured.Key, profile)
			}
			seenProfiles[profile] = struct{}{}
			page := Page{
				Key: configured.Key, URL: configured.URL, AccessProfile: profile,
				ExpectedStatusCode:      expectedStatusCode,
				ExpectedControlPageName: configured.ExpectedControlPageName,
				Locale:                  configured.Locale, Enabled: configured.Enabled,
				ArchiveMiscAssets: configured.ArchiveMiscAssets, Note: configured.Note,
			}
			key := routeKey(page.URL, page.AccessProfile)
			if previous, exists := pagesByRoute[key]; exists {
				return nil, fmt.Errorf("pages %q and %q configure the same URL and access profile", previous.Key, page.Key)
			}
			pagesByRoute[key] = page
			registry.pages = append(registry.pages, copyPage(page))
		}
	}

	for i, entry := range pageNames.Entries {
		if len(entry.Profiles) == 0 {
			return nil, fmt.Errorf("page-name map entry %d must specify at least one profile", i)
		}
		if strings.TrimSpace(entry.ExpectedControlPageName) == "" {
			return nil, fmt.Errorf("page-name map entry %d has an empty expected control-page name", i)
		}
		for _, profile := range entry.Profiles {
			if err := validateAccessProfile(profile); err != nil {
				return nil, fmt.Errorf("page-name map entry %d: %w", i, err)
			}
			key := routeKey(entry.URL, profile)
			page, exists := pagesByRoute[key]
			if !exists {
				return nil, fmt.Errorf("page-name map entry %d does not match a configured page URL and access profile %q", i, profile)
			}
			if _, exists := registry.expectedPageNames[key]; exists {
				return nil, fmt.Errorf("duplicate page-name map entry for %q and access profile %q", entry.URL, profile)
			}
			if page.ExpectedControlPageName != "" && page.ExpectedControlPageName != entry.ExpectedControlPageName {
				return nil, fmt.Errorf("page %q has conflicting expected control-page names %q and %q", page.Key, page.ExpectedControlPageName, entry.ExpectedControlPageName)
			}
			registry.expectedPageNames[key] = entry.ExpectedControlPageName
		}
	}

	for _, page := range registry.pages {
		if page.ExpectedControlPageName != "" {
			key := routeKey(page.URL, page.AccessProfile)
			if _, exists := registry.expectedPageNames[key]; !exists {
				registry.expectedPageNames[key] = page.ExpectedControlPageName
			}
		}
	}

	return registry, nil
}

func (r *Registry) Pages() []Page {
	pages := append([]Page(nil), r.pages...)
	for i := range pages {
		pages[i] = copyPage(pages[i])
	}
	return pages
}

func (r *Registry) EnabledPages() []Page {
	var pages []Page
	for _, page := range r.pages {
		if page.IsEnabled() {
			pages = append(pages, copyPage(page))
		}
	}
	return pages
}

func (r *Registry) SelectPages(keys, profiles []string) ([]Page, error) {
	selectedKeys := make(map[string]bool, len(keys))
	for _, key := range keys {
		selectedKeys[key] = false
	}
	selectedProfiles := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		if err := validateAccessProfile(profile); err != nil {
			return nil, err
		}
		selectedProfiles[profile] = true
	}
	var selected []Page
	for _, page := range r.pages {
		if !page.IsEnabled() || !selectedProfiles[page.AccessProfile] {
			continue
		}
		if len(selectedKeys) > 0 {
			if _, ok := selectedKeys[page.Key]; !ok {
				continue
			}
			selectedKeys[page.Key] = true
		}
		selected = append(selected, copyPage(page))
	}
	for _, key := range keys {
		if !selectedKeys[key] {
			return nil, fmt.Errorf("no enabled page %q matches the selected access profiles", key)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no enabled pages match the selected access profiles")
	}
	return selected, nil
}

func (r *Registry) FindPage(key, accessProfile string) (Page, error) {
	if err := validateAccessProfile(accessProfile); err != nil {
		return Page{}, err
	}
	for _, page := range r.pages {
		if page.Key != key || page.AccessProfile != accessProfile {
			continue
		}
		if !page.IsEnabled() {
			return Page{}, fmt.Errorf("page %q for access profile %q is disabled", key, accessProfile)
		}
		return copyPage(page), nil
	}
	return Page{}, fmt.Errorf("no configured page %q for access profile %q", key, accessProfile)
}

func copyPage(page Page) Page {
	if page.Enabled != nil {
		enabled := *page.Enabled
		page.Enabled = &enabled
	}
	return page
}

func (r *Registry) ExpectedControlPageName(page Page) (string, bool) {
	name, ok := r.expectedPageNames[routeKey(page.URL, page.AccessProfile)]
	return name, ok
}

func (r *Registry) PageURL(page Page) (string, error) {
	resolved, err := resolvePageURL(page.URL, r.pageBaseURL)
	if err != nil {
		return "", err
	}
	if !allowedURLHost(resolved.String(), r.allowedPageDomains) {
		return "", fmt.Errorf("page URL host %q is not in the page-domain allowlist", resolved.Hostname())
	}
	return resolved.String(), nil
}

func (r *Registry) AllowsPageURL(rawURL string) bool {
	return allowedURLHost(rawURL, r.allowedPageDomains)
}

func (r *Registry) AllowsAssetURL(rawURL string) bool {
	return allowedURLHost(rawURL, r.allowedAssetDomains)
}

func (r *Registry) ShouldSkipSourceMapURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if net.ParseIP(host) == nil {
		host, err = normalizeDomain(host)
		if err != nil {
			return false
		}
	}
	return allowedDomainHost(host, r.skipSourceMapHosts)
}

func (r *Registry) SourceMapRetrievalURL(rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || !r.AllowsAssetURL(rawURL) {
		return "", fmt.Errorf("source-map URL is invalid or outside the asset-domain allowlist")
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	destination, mapped := r.sourceMapHosts[host]
	if !mapped {
		return rawURL, nil
	}
	if parsed.Scheme != "https" || strings.Contains(parsed.Host, ":") {
		return "", fmt.Errorf("mapped source-map URLs must use HTTPS without an explicit port")
	}
	parsed.Host = destination
	retrievalURL := parsed.String()
	if !r.AllowsAssetURL(retrievalURL) {
		return "", fmt.Errorf("source-map retrieval host is outside the asset-domain allowlist")
	}
	return retrievalURL, nil
}

func decodeFile(path string, target any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("multiple JSON values in %q", path)
		}
		return err
	}

	return nil
}

func parseDomains(domains []string) (map[string]struct{}, error) {
	parsed := make(map[string]struct{}, len(domains))
	for _, domain := range domains {
		var normalized string
		if domain == "*" {
			normalized = domain
		} else if strings.HasPrefix(domain, "*.") {
			suffix, err := normalizeDomain(domain[2:])
			if err != nil || net.ParseIP(suffix) != nil {
				return nil, fmt.Errorf("invalid wildcard hostname %q", domain)
			}
			normalized = "*." + suffix
		} else {
			var err error
			normalized, err = normalizeDomain(domain)
			if err != nil {
				return nil, err
			}
		}
		if _, exists := parsed[normalized]; exists {
			return nil, fmt.Errorf("duplicate domain %q", domain)
		}
		parsed[normalized] = struct{}{}
	}
	return parsed, nil
}

func normalizeDomain(domain string) (string, error) {
	if domain == "" || strings.TrimSpace(domain) != domain || strings.ContainsAny(domain, "/*:@?#") {
		return "", fmt.Errorf("invalid exact hostname %q", domain)
	}

	domain = strings.TrimSuffix(strings.ToLower(domain), ".")
	if domain == "" {
		return "", fmt.Errorf("invalid exact hostname")
	}
	if net.ParseIP(domain) != nil {
		return domain, nil
	}

	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid exact hostname %q", domain)
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return "", fmt.Errorf("invalid exact hostname %q", domain)
			}
		}
	}
	return domain, nil
}

func validateAccessProfile(profile string) error {
	if profile != Unauthenticated && profile != Authenticated {
		return fmt.Errorf("invalid access profile %q", profile)
	}
	return nil
}

func validatePageURL(rawURL string, baseURL *url.URL, allowedDomains map[string]struct{}) error {
	parsed, err := resolvePageURL(rawURL, baseURL)
	if err != nil {
		return err
	}
	if !allowedURLHost(parsed.String(), allowedDomains) {
		return fmt.Errorf("page URL host %q is not in the page-domain allowlist", parsed.Hostname())
	}
	return nil
}

func resolvePageURL(rawURL string, baseURL *url.URL) (*url.URL, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid page URL %q: %w", rawURL, err)
	}
	if parsed.User != nil || parsed.Fragment != "" {
		return nil, fmt.Errorf("page URL %q must not contain credentials or a fragment", rawURL)
	}
	if parsed.IsAbs() {
		if parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return nil, fmt.Errorf("page URL %q must be an absolute HTTP(S) URL", rawURL)
		}
		return parsed, nil
	}
	if parsed.Scheme != "" || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || baseURL == nil {
		return nil, fmt.Errorf("page route %q must be an absolute path and have a page base URL", rawURL)
	}

	return baseURL.ResolveReference(parsed), nil
}

func parseBaseURL(rawURL string, allowedDomains map[string]struct{}) (*url.URL, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if !parsed.IsAbs() || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, fmt.Errorf("must be an absolute HTTP(S) origin")
	}
	if parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, fmt.Errorf("must be an origin without credentials, path, query, or fragment")
	}
	if !allowedURLHost(rawURL, allowedDomains) {
		return nil, fmt.Errorf("host %q is not in the page-domain allowlist", parsed.Hostname())
	}
	return parsed, nil
}

func allowedURLHost(rawURL string, allowedDomains map[string]struct{}) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil || !parsed.IsAbs() || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return false
	}
	if _, ok := allowedDomains["*"]; ok {
		return true
	}
	host := strings.ToLower(parsed.Hostname())
	if net.ParseIP(host) == nil {
		host, err = normalizeDomain(host)
		if err != nil {
			return false
		}
	}
	return allowedDomainHost(host, allowedDomains)
}

func allowedDomainHost(host string, allowedDomains map[string]struct{}) bool {
	if _, ok := allowedDomains["*"]; ok {
		return true
	}
	if _, ok := allowedDomains[host]; ok {
		return true
	}
	for i := strings.IndexByte(host, '.'); i >= 0; {
		if _, ok := allowedDomains["*."+host[i+1:]]; ok {
			return true
		}
		next := strings.IndexByte(host[i+1:], '.')
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

func routeKey(rawURL, accessProfile string) string {
	return rawURL + "\x00" + accessProfile
}
