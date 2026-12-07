package html

import (
	"testing"
)

func TestFindNestedElementsAndAttributes(t *testing.T) {
	document, err := Parse([]byte(`<html><head><meta data-internal-page-name="Home"></head><body><main><script src="/app.js"></script></main></body></html>`))
	if err != nil {
		t.Fatal(err)
	}

	meta := FindFirst(document, "meta")
	if got, ok := Attribute(meta, "data-internal-page-name"); !ok || got != "Home" {
		t.Fatalf("Attribute() = %q, %t; want %q, true", got, ok, "Home")
	}

	scripts := FindAll(document, "script")
	if len(scripts) != 1 {
		t.Fatalf("FindAll(script) returned %d nodes; want 1", len(scripts))
	}
	if got, ok := Attribute(scripts[0], "src"); !ok || got != "/app.js" {
		t.Fatalf("Attribute() = %q, %t; want %q, true", got, ok, "/app.js")
	}
}

func TestFindHandlesNilRoot(t *testing.T) {
	if FindFirst(nil, "meta") != nil {
		t.Fatal("FindFirst(nil) should return nil")
	}
	if got := FindAll(nil, "meta"); len(got) != 0 {
		t.Fatalf("FindAll(nil) returned %d nodes; want 0", len(got))
	}
	if value, ok := Attribute(nil, "name"); value != "" || ok {
		t.Fatalf("Attribute(nil) = %q, %t; want empty, false", value, ok)
	}

}
