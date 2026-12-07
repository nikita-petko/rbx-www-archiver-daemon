package bundle

import (
	"strings"
	"testing"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/html"
)

func TestDiscoverBundleReferencesAndMetadata(t *testing.T) {
	document, err := html.Parse([]byte(`
		<html><head>
			<script src="/home.js" data-bundlename="Home" data-bundle-source="home"></script>
			<script src="/home.js" data-bundlename="HomeAlias" data-bundle-source="navigation"></script>
			<link rel="modulepreload" href="/module.js" data-bundle-source="module">
			<script>var inlineOnly = true;</script>
		</head><body></body></html>
	`))
	if err != nil {
		t.Fatal(err)
	}

	got, truncated := Discover(document, 10)
	if truncated || len(got) != 2 {
		t.Fatalf("Discover() returned %d references, truncated=%t; want two complete references", len(got), truncated)
	}
	reference := got[0]
	if reference.URL != "/home.js" ||
		strings.Join(reference.Names, ",") != "Home,HomeAlias" ||
		strings.Join(reference.Sources, ",") != "home,navigation" {
		t.Fatalf("reference = %#v", reference)
	}
	if got[1].URL != "/module.js" || strings.Join(got[1].Sources, ",") != "module" {
		t.Fatalf("modulepreload reference = %#v", got[1])
	}
}

func TestDiscoverRespectsReferenceLimit(t *testing.T) {
	document, err := html.Parse([]byte(`<html><head><script src="/one.js"></script><script src="/two.js"></script><script src="/three.js"></script></head></html>`))
	if err != nil {
		t.Fatal(err)
	}

	got, truncated := Discover(document, 2)
	if len(got) != 2 || !truncated {
		t.Fatalf("Discover() returned %d references, truncated=%t; want two and truncated", len(got), truncated)
	}
}
