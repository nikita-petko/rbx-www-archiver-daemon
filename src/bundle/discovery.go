package bundle

import (
	"strings"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/html"
	gohtml "golang.org/x/net/html"
)

type Reference struct {
	URL       string
	AssetType string
	Names     []string
	Sources   []string
}

func Discover(document *gohtml.Node, limit int) ([]Reference, bool) {
	if limit <= 0 {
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
				} else if len(references) < limit {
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
