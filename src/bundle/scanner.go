package bundle

import (
	"regexp"
	"strings"
)

var (
	javascriptURLPattern  = regexp.MustCompile(`(?i)["']((?:(?:https?:)?//|/|\./|\.\./)?[^"'\\\s]+\.m?js(?:\?[^"'\\\s]*)?)["']`)
	jsFilenameField       = regexp.MustCompile(`(?i)(?:^|[,{])\s*(?:["']?filename["']?)\s*:\s*$`)
	jsConcatArgument      = regexp.MustCompile(`\.concat\s*\([^()]*$`)
	jsLiteralImport       = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_$])(?:import|require|Worker|SharedWorker|importScripts)\s*\(\s*$`)
	sourceMapLinePattern  = regexp.MustCompile(`(?m)//[#@]\s*sourceMappingURL\s*=\s*([^\s]+)`)
	sourceMapBlockPattern = regexp.MustCompile(`/\*[#@]\s*sourceMappingURL\s*=\s*([^*]+)\*/`)
)

type JavaScriptReferences struct {
	Bundles    []string
	SourceMaps []string
	Truncated  bool
}

func ScanJavaScript(content []byte, limit int) JavaScriptReferences {
	result := JavaScriptReferences{}
	if limit <= 0 {
		result.Truncated = len(content) > 0
		return result
	}

	result.Bundles, result.Truncated = uniqueBundleMatches(content, limit)
	lineMaps, lineTruncated := uniqueMatches(sourceMapLinePattern, content, limit)
	blockMaps, blockTruncated := uniqueMatches(sourceMapBlockPattern, content, limit)
	for i := range lineMaps {
		lineMaps[i] = strings.TrimRight(lineMaps[i], ";")
	}
	for i := range blockMaps {
		blockMaps[i] = strings.TrimSpace(blockMaps[i])
	}
	var mapTruncated bool
	result.SourceMaps, mapTruncated = mergeLimited(lineMaps, blockMaps, limit)
	result.Truncated = result.Truncated || lineTruncated || blockTruncated || mapTruncated
	return result
}

func uniqueBundleMatches(content []byte, limit int) ([]string, bool) {
	results := make([]string, 0)
	seen := make(map[string]struct{})
	offset := 0
	for offset < len(content) {
		location := javascriptURLPattern.FindSubmatchIndex(content[offset:])
		if location == nil {
			break
		}
		start := offset + location[0]
		end := offset + location[1]
		value := string(content[offset+location[2] : offset+location[3]])
		offset = end
		if !isBundleReference(content, start, end, value) {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		if len(results) >= limit {
			return results, true
		}
		seen[value] = struct{}{}
		results = append(results, value)
	}
	return results, false
}

func isBundleReference(content []byte, start, end int, value string) bool {
	for end < len(content) && (content[end] == ' ' || content[end] == '\t' || content[end] == '\r' || content[end] == '\n') {
		end++
	}
	if end < len(content) && content[end] == ':' {
		return false
	}
	contextStart := max(0, start-256)
	prefix := content[contextStart:start]
	if jsFilenameField.Match(prefix) || jsConcatArgument.Match(prefix) {
		return false
	}
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, "./") ||
		strings.HasPrefix(value, "../") || strings.HasPrefix(strings.ToLower(value), "https://") ||
		strings.HasPrefix(strings.ToLower(value), "http://") {
		return true
	}
	return jsLiteralImport.Match(prefix)
}

func uniqueMatches(pattern *regexp.Regexp, content []byte, limit int) ([]string, bool) {
	results := make([]string, 0, limit)
	seen := make(map[string]struct{}, limit)
	offset := 0
	for offset < len(content) {
		location := pattern.FindSubmatchIndex(content[offset:])
		if location == nil {
			break
		}
		matchEnd := offset + location[1]
		value := ""
		if len(location) >= 4 && location[2] >= 0 && location[3] >= 0 {
			value = strings.TrimSpace(string(content[offset+location[2] : offset+location[3]]))
		}
		offset = matchEnd
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		if len(results) >= limit {
			return results, true
		}
		seen[value] = struct{}{}
		results = append(results, value)
	}
	return results, false
}

func mergeLimited(first, second []string, limit int) ([]string, bool) {
	results := make([]string, 0, limit)
	seen := make(map[string]struct{}, limit)
	for _, values := range [][]string{first, second} {
		for _, value := range values {
			if _, exists := seen[value]; exists {
				continue
			}
			if len(results) >= limit {
				return results, true
			}
			seen[value] = struct{}{}
			results = append(results, value)
		}
	}
	return results, false
}
