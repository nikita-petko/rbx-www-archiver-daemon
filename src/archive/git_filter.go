package archive

import (
	"fmt"
	"path"
	"strings"
)

type GitCommitFilter struct {
	includeAll                   bool
	defaultEverythingExceptState bool
	selectors                    map[string]map[string]struct{}
}

// CategorizedFilterValues returns one filter value for each selected commit
// category, in stable commit order.
func (filter GitCommitFilter) CategorizedFilterValues() []string {
	categories := []string{"pages", "bundles", "misc-assets", "sources", "state"}
	values := make([]string, 0, len(categories))
	for _, category := range categories {
		if filter.includeAll {
			values = append(values, category)
			continue
		}
		if filter.defaultEverythingExceptState {
			if category == "state" {
				continue
			}
			values = append(values, category)
			continue
		}
		subcategories := filter.selectors[category]
		if len(subcategories) == 0 {
			continue
		}
		if _, all := subcategories[""]; all {
			values = append(values, category)
			continue
		}
		selectedValues := make([]string, 0, len(subcategories))
		for _, subcategory := range []string{"html", "metadata", "js", "css", "source-map", "asset", "tree"} {
			if _, selected := subcategories[subcategory]; selected {
				selectedValues = append(selectedValues, category+":"+subcategory)
			}
		}
		if len(selectedValues) > 0 {
			values = append(values, strings.Join(selectedValues, ","))
		}
	}
	return values
}

func ParseGitCommitFilter(value string) (GitCommitFilter, error) {
	filter := GitCommitFilter{selectors: make(map[string]map[string]struct{})}
	if strings.TrimSpace(value) == "" {
		filter.defaultEverythingExceptState = true
		return filter, nil
	}

	for _, rawSelector := range strings.Split(value, ",") {
		selector := strings.TrimSpace(strings.ToLower(rawSelector))
		if selector == "" {
			return GitCommitFilter{}, fmt.Errorf("Git commit filter contains an empty selector")
		}
		if selector == "all" {
			if len(strings.Split(value, ",")) != 1 {
				return GitCommitFilter{}, fmt.Errorf("Git commit filter selector \"all\" cannot be combined with other selectors")
			}
			filter.includeAll = true
			return filter, nil
		}
		parts := strings.Split(selector, ":")
		if len(parts) > 2 {
			return GitCommitFilter{}, fmt.Errorf("invalid Git commit filter selector %q", rawSelector)
		}
		category, ok := canonicalGitCommitCategory(parts[0])
		if !ok {
			return GitCommitFilter{}, fmt.Errorf("unknown Git commit filter category %q", parts[0])
		}
		subcategory := ""
		if len(parts) == 2 {
			subcategory, ok = canonicalGitCommitSubcategory(category, parts[1])
			if !ok {
				return GitCommitFilter{}, fmt.Errorf("unknown Git commit filter subcategory %q for %q", parts[1], parts[0])
			}
		}
		if filter.selectors[category] == nil {
			filter.selectors[category] = make(map[string]struct{})
		}
		filter.selectors[category][subcategory] = struct{}{}
	}
	return filter, nil
}

func (filter GitCommitFilter) IncludesState() bool {
	return filter.includeAll || filter.includes("state", "")
}

func (filter GitCommitFilter) IncludesPath(value string) bool {
	if filter.includeAll {
		return true
	}
	category, subcategory := classifyGitCommitPath(value)
	if category == "" {
		return filter.defaultEverythingExceptState
	}
	if filter.defaultEverythingExceptState {
		return category != "state"
	}
	return filter.includes(category, "") || filter.includes(category, subcategory)
}

func (filter GitCommitFilter) includes(category, subcategory string) bool {
	subcategories := filter.selectors[category]
	if _, all := subcategories[""]; all {
		return true
	}
	_, exists := subcategories[subcategory]
	return exists
}

func (filter GitCommitFilter) FilterPaths(paths []string) []string {
	filtered := make([]string, 0, len(paths))
	for _, value := range paths {
		if filter.IncludesPath(value) {
			filtered = append(filtered, value)
		}
	}
	return filtered
}

func canonicalGitCommitCategory(value string) (string, bool) {
	switch value {
	case "page", "pages", "misc-pages":
		return "pages", true
	case "bundle", "bundles":
		return "bundles", true
	case "misc-asset", "misc-assets":
		return "misc-assets", true
	case "source", "sources":
		return "sources", true
	case "state":
		return "state", true
	default:
		return "", false
	}
}

func canonicalGitCommitSubcategory(category, value string) (string, bool) {
	switch category {
	case "pages":
		switch value {
		case "html":
			return value, true
		case "metadata":
			return value, true
		}
	case "bundles":
		switch value {
		case "js", "javascript":
			return "js", true
		case "css":
			return value, true
		case "metadata":
			return value, true
		case "source-map", "source-maps", "map", "maps":
			return "source-map", true
		}
	case "misc-assets":
		if value == "asset" || value == "assets" {
			return "asset", true
		}
	case "sources":
		if value == "tree" {
			return value, true
		}
	}
	return "", false
}

func classifyGitCommitPath(value string) (string, string) {
	value = path.Clean(strings.ReplaceAll(value, "\\", "/"))
	if value == "." || strings.HasPrefix(value, "../") || strings.HasPrefix(value, "/") {
		return "", ""
	}
	parts := strings.Split(value, "/")
	switch parts[0] {
	case "state":
		return "state", ""
	case "bundles":
		switch {
		case path.Base(value) == "bundle.js":
			return "bundles", "js"
		case path.Base(value) == "bundle.css":
			return "bundles", "css"
		case path.Base(value) == "metadata.json":
			return "bundles", "metadata"
		case strings.Contains(value, "/source-maps/"):
			return "bundles", "source-map"
		default:
			return "bundles", ""
		}
	case "pages", "misc-pages":
		switch path.Base(value) {
		case "page.html":
			return "pages", "html"
		case "metadata.json":
			return "pages", "metadata"
		default:
			return "pages", ""
		}
	case "misc-assets":
		return "misc-assets", "asset"
	case "sources":
		return "sources", "tree"
	default:
		return "", ""
	}
}
