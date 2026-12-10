package bundle

import (
	"bytes"
	"strings"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/html"
	gohtml "golang.org/x/net/html"
)

type RobloxBundleHeader struct {
	Name  string
	Key   string
	Files []string
}

func ParseRobloxBundleHeader(content []byte) RobloxBundleHeader {
	var header RobloxBundleHeader
	seenFiles := make(map[string]struct{})
	for _, line := range bytes.Split(content, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte(";// bundle:")) {
			value := strings.TrimSpace(string(bytes.TrimPrefix(line, []byte(";// bundle:"))))
			if separator := strings.LastIndex(value, "___"); separator > 0 {
				version := strings.TrimSuffix(value[separator+3:], "_m")
				if len(version) > 0 && len(version) < len(value[separator+3:]) && isHexString(version) {
					header.Name = strings.TrimSpace(value[:separator])
					header.Key = value
				}
			}
		}
		if bytes.HasPrefix(line, []byte(";// files:")) {
			value := strings.TrimSpace(string(bytes.TrimPrefix(line, []byte(";// files:"))))
			for _, file := range strings.Split(value, ",") {
				file = strings.TrimSpace(file)
				if _, exists := seenFiles[file]; file != "" && !exists {
					seenFiles[file] = struct{}{}
					header.Files = append(header.Files, file)
				}
			}
		}
	}
	return header
}

func isHexString(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') &&
			(character < 'A' || character > 'F') {
			return false
		}
	}
	return true
}

type Reference struct {
	URL       string
	AssetType string
	Names     []string
	Sources   []string
}

func Discover(document *gohtml.Node, limit int) ([]Reference, bool) {
	if limit < 0 {
		return nil, document != nil
	}

	references := make([]Reference, 0)
	byURL := make(map[string]int)
	truncated := false
	var visit func(*gohtml.Node)
	visit = func(node *gohtml.Node) {
		if node.Type == gohtml.ElementNode {
			rawURL, assetType, hasURL := bundleURLAttribute(node)
			rawURL = strings.TrimSpace(rawURL)
			if hasURL && rawURL != "" {
				name, _ := html.Attribute(node, "data-bundlename")
				source, _ := html.Attribute(node, "data-bundle-source")
				name = strings.TrimSpace(name)
				source = strings.TrimSpace(source)

				if index, exists := byURL[rawURL]; exists {
					references[index].Names = appendUnique(references[index].Names, name)
					references[index].Sources = appendUnique(references[index].Sources, source)
				} else if limit == 0 || len(references) < limit {
					byURL[rawURL] = len(references)
					references = append(references, Reference{
						URL:       rawURL,
						AssetType: assetType,
						Names:     appendUnique(nil, name),
						Sources:   appendUnique(nil, source),
					})
				} else {
					truncated = true
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	if document != nil {
		visit(document)
	}
	return references, truncated
}

func bundleURLAttribute(node *gohtml.Node) (string, string, bool) {
	switch {
	case strings.EqualFold(node.Data, "script"):
		rawURL, ok := html.Attribute(node, "src")
		return rawURL, "javascript", ok
	case strings.EqualFold(node.Data, "link"):
		rel, _ := html.Attribute(node, "rel")
		as, _ := html.Attribute(node, "as")
		if hasRelToken(rel, "modulepreload") ||
			(hasRelToken(rel, "preload") && strings.EqualFold(as, "script")) {
			rawURL, ok := html.Attribute(node, "href")
			return rawURL, "javascript", ok
		}
		if hasRelToken(rel, "stylesheet") ||
			(hasRelToken(rel, "preload") && strings.EqualFold(as, "style")) {
			rawURL, ok := html.Attribute(node, "href")
			return rawURL, "css", ok
		}
	}
	return "", "", false
}

func hasRelToken(rel, token string) bool {
	for _, value := range strings.Fields(rel) {
		if strings.EqualFold(value, token) {
			return true
		}
	}
	return false
}

func appendUnique(values []string, value string) []string {
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
