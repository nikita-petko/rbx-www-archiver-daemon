package crawler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	crawlerhttp "github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/http"
	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/registry"
)

const authenticatedUserURL = "https://users.roblox.com/v1/users/authenticated"

func SelectCrawlPages(ctx context.Context, site *registry.Registry, pageKeys, accessProfiles, cookie string) ([]registry.Page, string, error) {
	return selectCrawlPages(ctx, site, pageKeys, accessProfiles, cookie, ValidateAuthentication)
}

func selectCrawlPages(ctx context.Context, site *registry.Registry, pageKeys, accessProfiles, cookie string, validate func(context.Context, string) error) ([]registry.Page, string, error) {
	keys, err := parseSelection(pageKeys)
	if err != nil {
		return nil, "", fmt.Errorf("invalid page keys: %w", err)
	}
	profiles, err := parseSelection(accessProfiles)
	if err != nil {
		return nil, "", fmt.Errorf("invalid access profiles: %w", err)
	}
	if len(profiles) == 0 {
		profiles = []string{registry.Unauthenticated}
		if cookie != "" {
			profiles = append(profiles, registry.Authenticated)
		}
	}
	hasAuth, hasUnauth := false, false
	for _, profile := range profiles {
		switch profile {
		case registry.Authenticated:
			hasAuth = true
		case registry.Unauthenticated:
			hasUnauth = true
		default:
			return nil, "", fmt.Errorf("invalid access profile %q", profile)
		}
	}
	pages, err := site.SelectPages(keys, profiles)
	if err != nil {
		return nil, "", err
	}
	if !hasAuth {
		return pages, "", nil
	}
	if err := validate(ctx, cookie); err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if !hasUnauth {
			return nil, "", fmt.Errorf("authenticated profile unavailable: %w", err)
		}
		filtered := make([]registry.Page, 0, len(pages))
		for _, page := range pages {
			if page.AccessProfile == registry.Unauthenticated {
				filtered = append(filtered, page)
			}
		}
		if len(filtered) == 0 {
			return nil, "", fmt.Errorf("authenticated profile unavailable and no unauthenticated pages match: %w", err)
		}
		return filtered, fmt.Sprintf("Skipping authenticated pages: %v", err), nil
	}
	return pages, "", nil
}

func parseSelection(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var values []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		value := strings.TrimSpace(part)
		if value == "" {
			return nil, fmt.Errorf("empty list item")
		}
		if !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	return values, nil
}

func ValidateAuthentication(ctx context.Context, cookie string) error {
	return validateAuthentication(ctx, cookie, authenticatedUserURL)
}

func validateAuthentication(ctx context.Context, cookie, endpoint string) error {
	if cookie == "" {
		return fmt.Errorf("ROBLOX_AUTH_COOKIE is not set")
	}
	if strings.ContainsAny(cookie, "\r\n;") {
		return fmt.Errorf("ROBLOX_AUTH_COOKIE contains invalid characters")
	}
	headers := make(http.Header)
	headers.Set("Cookie", ".ROBLOSECURITY="+cookie)
	response, err := crawlerhttp.DoWithRedirectPolicy(ctx, http.MethodGet, endpoint, headers, nil, func(*http.Request) bool { return false })
	if err != nil {
		return fmt.Errorf("authentication verification request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("authentication verification returned HTTP status %d", response.StatusCode)
	}
	var user struct {
		ID int64 `json:"id"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	if err := decoder.Decode(&user); err != nil || user.ID <= 0 {
		return fmt.Errorf("authentication verification returned an invalid user response")
	}
	return nil
}
