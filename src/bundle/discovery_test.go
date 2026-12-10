package bundle

import (
	"strings"
	"testing"

	"github.vmminfra.dev/mfdlabs/rbx-www-archiver-daemon/html"
)

func TestParseRobloxBundleHeader(t *testing.T) {
	got := ParseRobloxBundleHeader([]byte(`;// bundle: pageEnd___6794ac29c438811f1d8dcb8b52bffe01_m
;// files: ~/Generated/js/one.js, /root.js, utilities/dialog.js, ~/Generated/js/one.js
var Roblox = Roblox || {};
`))
	if got.Name != "pageEnd" {
		t.Fatalf("bundle name = %q; want pageEnd", got.Name)
	}
	if got.Key != "pageEnd___6794ac29c438811f1d8dcb8b52bffe01_m" {
		t.Fatalf("bundle key = %q", got.Key)
	}
	if strings.Join(got.Files, ",") != "~/Generated/js/one.js,/root.js,utilities/dialog.js" {
		t.Fatalf("bundle files = %#v", got.Files)
	}

	got = ParseRobloxBundleHeader([]byte(`;// bundle: malformed___not-a-hash_m
;// files: valid.js`))
	if got.Name != "" || strings.Join(got.Files, ",") != "valid.js" {
		t.Fatalf("malformed bundle header = %#v", got)
	}
}

func TestDiscoverBundleReferencesAndMetadata(t *testing.T) {
	document, err := html.Parse([]byte(`
		<html><head>
			<script src="/home.js" data-bundlename="Home" data-bundle-source="home"></script>
			<script src="/home.js" data-bundlename="HomeAlias" data-bundle-source="navigation"></script>
			<link rel="modulepreload" href="/module.js" data-bundle-source="module">
			<link rel="stylesheet" href="/site.css">
			<link rel="preload" as="style" href="/preloaded.css">
			<script>var inlineOnly = true;</script>
		</head><body></body></html>
	`))
	if err != nil {
		t.Fatal(err)
	}

	got, truncated := Discover(document, 10)
	if truncated || len(got) != 4 {
		t.Fatalf("Discover() returned %d references, truncated=%t; want four complete references", len(got), truncated)
	}
	reference := got[0]
	if reference.URL != "/home.js" || reference.AssetType != "javascript" ||
		strings.Join(reference.Names, ",") != "Home,HomeAlias" ||
		strings.Join(reference.Sources, ",") != "home,navigation" {
		t.Fatalf("reference = %#v", reference)
	}
	if got[1].URL != "/module.js" || got[1].AssetType != "javascript" || strings.Join(got[1].Sources, ",") != "module" {
		t.Fatalf("modulepreload reference = %#v", got[1])
	}
	if got[2].URL != "/site.css" || got[2].AssetType != "css" ||
		got[3].URL != "/preloaded.css" || got[3].AssetType != "css" {
		t.Fatalf("stylesheet references = %#v, %#v", got[2], got[3])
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

	got, truncated = Discover(document, 0)
	if len(got) != 3 || truncated {
		t.Fatalf("Discover() with no limit returned %d references, truncated=%t; want three complete references", len(got), truncated)
	}
}

func TestScanJavaScriptFindsNestedBundlesAndSourceMaps(t *testing.T) {
	content := []byte(`
		import("./chunks/async.js");
		var worker = new Worker("/workers/render.mjs");
		//# sourceMappingURL=../maps/main.js.map
		/*# sourceMappingURL=main-inline.js.map */
	`)
	got := ScanJavaScript(content, 10)
	if got.Truncated || strings.Join(got.Bundles, ",") != "./chunks/async.js,/workers/render.mjs" {
		t.Fatalf("nested bundle refs = %#v", got)
	}
	if strings.Join(got.SourceMaps, ",") != "../maps/main.js.map,main-inline.js.map" {
		t.Fatalf("source-map refs = %#v", got.SourceMaps)
	}
}

func TestScanJavaScriptDeduplicatesAndCapsReferences(t *testing.T) {
	content := []byte(`import("./a.js"); import("./a.js"); import("./b.js");`)
	got := ScanJavaScript(content, 1)
	if !got.Truncated || len(got.Bundles) != 1 || got.Bundles[0] != "./a.js" {
		t.Fatalf("capped JavaScript refs = %#v", got)
	}
}

func TestScanJavaScriptIgnoresModuleKeysAndNonURLFragments(t *testing.T) {
	content := []byte(`
		var modules = {"./local.js": 12, "./another.js": 34};
		var debug = {fileName:"/Users/developer/src/widget.js"};
		var library = "cdn.example.test/vendor/library.js";
		var part = prefix.concat("/api.js");
		var worker = new Worker("/workers/render.mjs");
		import("./local.js");
		import("chunk.js");
		require("../other.js");
		//# sourceMappingURL=app.js.map
	`)
	got := ScanJavaScript(content, 3)
	if !got.Truncated || strings.Join(got.Bundles, ",") != "/workers/render.mjs,./local.js,chunk.js" {
		t.Fatalf("nested bundle refs = %#v; want three real references and truncation", got)
	}

	full := ScanJavaScript(content, 10)
	if full.Truncated || strings.Join(full.Bundles, ",") != "/workers/render.mjs,./local.js,chunk.js,../other.js" {
		t.Fatalf("nested bundle refs = %#v; want only actual URL references", full)
	}
	unlimited := ScanJavaScript(content, 0)
	if unlimited.Truncated || strings.Join(unlimited.Bundles, ",") != strings.Join(full.Bundles, ",") {
		t.Fatalf("unlimited nested bundle refs = %#v; want %#v", unlimited, full.Bundles)
	}
	if strings.Join(full.SourceMaps, ",") != "app.js.map" {
		t.Fatalf("source-map refs = %#v", full.SourceMaps)
	}
}

func TestScanJavaScriptUsesLiteralLoadReferences(t *testing.T) {
	content := []byte(`
		var filenames = ["/init.js", "/main.min.js"];
		filename.indexOf("/captcha.js");
		var endpoint = host + "/index.js";
		var modules = {"../../node_modules/tslib/tslib.es6.mjs": function() {}};
		var internal = r("../../node_modules/tslib/tslib.es6.mjs");
		loadScript("roblox", roblox_domains.www + "/js/roblox.js", callback);
		import("./dynamic.js");
		import("./chunk-" + name + ".js");
		import "side-effect.js";
		import widget from "./widget.js";
		new Worker("/worker.js");
		script.src = "/script.js";
	`)
	got := ScanJavaScript(content, 20)
	want := "./dynamic.js,side-effect.js,./widget.js,/worker.js,/script.js"
	if got.Truncated || strings.Join(got.Bundles, ",") != want {
		t.Fatalf("nested bundle refs = %#v; want %s", got, want)
	}
}

func TestScanCSSFindsImportsAndSourceMaps(t *testing.T) {
	content := []byte(`
		/* @import "ignored.css"; */
		@import url("./base.css");
		@import "../theme.css" screen;
		@import url(data:text/css;base64,abc);
		/*# sourceMappingURL=maps/site.css.map */
	`)
	got := ScanCSS(content, 10)
	if got.Truncated || strings.Join(got.Imports, ",") != "./base.css,../theme.css" ||
		strings.Join(got.SourceMaps, ",") != "maps/site.css.map" {
		t.Fatalf("CSS references = %#v", got)
	}
	unlimited := ScanCSS(content, 0)
	if unlimited.Truncated || strings.Join(unlimited.Imports, ",") != strings.Join(got.Imports, ",") ||
		strings.Join(unlimited.SourceMaps, ",") != strings.Join(got.SourceMaps, ",") {
		t.Fatalf("unlimited CSS references = %#v; want %#v", unlimited, got)
	}
}
