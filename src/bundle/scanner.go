package bundle

import (
	"regexp"
	"strings"
)

var (
	javascriptURLPattern  = regexp.MustCompile(`(?i)["']((?:(?:https?:)?//|/|\./|\.\./)?[^"'\\\s]+\.m?js(?:\?[^"'\\\s]*)?)["']`)
	jsLiteralImport       = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_$])(?:import|require|Worker|SharedWorker|importScripts)\s*\(\s*$`)
	jsScriptSource        = regexp.MustCompile(`\.\s*src\s*=\s*$`)
	jsStaticImport        = regexp.MustCompile(`(?:^|[;{}\r\n])\s*import\s+(?:[a-zA-Z0-9_$*{},\s]+\s+from\s+)?$`)
	sourceMapLinePattern  = regexp.MustCompile(`(?m)//[#@]\s*sourceMappingURL\s*=\s*([^\s]+)`)
	sourceMapBlockPattern = regexp.MustCompile(`/\*[#@]\s*sourceMappingURL\s*=\s*([^*]+)\*/`)
	cssCommentPattern     = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssImportPattern      = regexp.MustCompile(`(?is)@import\s+(?:url\(\s*(?:"([^"]+)"|'([^']+)'|([^)\s]+))\s*\)|"([^"]+)"|'([^']+)')`)
)

type JavaScriptReferences struct {
	Bundles    []string
	SourceMaps []string
	Truncated  bool
}

type CSSReferences struct {
	Imports    []string
	SourceMaps []string
	Truncated  bool
}

func ScanCSS(content []byte, limit int) CSSReferences {
	result := CSSReferences{}
	if limit < 0 {
		result.Truncated = len(content) > 0
		return result
	}

	cleaned := cssCommentPattern.ReplaceAll(content, []byte(" "))
	offset := 0
	seen := make(map[string]struct{})
	for offset < len(cleaned) {
		location := cssImportPattern.FindSubmatchIndex(cleaned[offset:])
		if location == nil {
			break
		}
		matchEnd := offset + location[1]
		value := ""
		for group := 2; group < len(location); group += 2 {
			if location[group] >= 0 && location[group+1] >= 0 {
				value = strings.TrimSpace(string(cleaned[offset+location[group] : offset+location[group+1]]))
				break
			}
		}
		offset = matchEnd
		if value == "" || strings.HasPrefix(strings.ToLower(value), "data:") {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		if limit > 0 && len(result.Imports) >= limit {
			result.Truncated = true
			break
		}
		seen[value] = struct{}{}
		result.Imports = append(result.Imports, value)
	}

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

func ScanJavaScript(content []byte, limit int) JavaScriptReferences {
	result := JavaScriptReferences{}
	if limit < 0 {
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
		if !isBundleReference(content, start, end) {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		if limit > 0 && len(results) >= limit {
			return results, true
		}
		seen[value] = struct{}{}
		results = append(results, value)
	}
	return results, false
}

func isBundleReference(content []byte, start, end int) bool {
	for end < len(content) && (content[end] == ' ' || content[end] == '\t' || content[end] == '\r' || content[end] == '\n') {
		end++
	}
	if end < len(content) && (content[end] == ':' || content[end] == '+' || content[end] == '.') {
		return false
	}
	contextStart := max(0, start-256)
	prefix := content[contextStart:start]
	return jsLiteralImport.Match(prefix) || jsScriptSource.Match(prefix) || jsStaticImport.Match(prefix)
}

func uniqueMatches(pattern *regexp.Regexp, content []byte, limit int) ([]string, bool) {
	capacity := max(0, limit)
	results := make([]string, 0, capacity)
	seen := make(map[string]struct{}, capacity)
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
		if limit > 0 && len(results) >= limit {
			return results, true
		}
		seen[value] = struct{}{}
		results = append(results, value)
	}
	return results, false
}

func mergeLimited(first, second []string, limit int) ([]string, bool) {
	capacity := max(0, limit)
	results := make([]string, 0, capacity)
	seen := make(map[string]struct{}, capacity)
	for _, values := range [][]string{first, second} {
		for _, value := range values {
			if _, exists := seen[value]; exists {
				continue
			}
			if limit > 0 && len(results) >= limit {
				return results, true
			}
			seen[value] = struct{}{}
			results = append(results, value)
		}
	}
	return results, false
}
