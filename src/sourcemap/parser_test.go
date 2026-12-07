package sourcemap

import (
	"reflect"
	"testing"
)

func TestParseSourceMap(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		want    []Source
		wantErr bool
	}{
		{
			name: "flat",
			data: `{"sources":["a.js","b.js","missing.js"],"sourcesContent":["one","two"]}`,
			want: []Source{{Path: "a.js", Content: "one"}, {Path: "b.js", Content: "two"}},
		},
		{
			name: "sections",
			data: `{"sources":["ignored.js"],"sourcesContent":["ignored"],"sections":[{"map":{"sources":["a.js"],"sourcesContent":["one"]}},{"map":{"sources":["a.js","b.js"],"sourcesContent":["updated","two"]}}]}`,
			want: []Source{
				{Path: "ignored.js", Content: "ignored"},
				{Path: "a.js", Content: "one"},
				{Path: "a.js", Content: "updated"},
				{Path: "b.js", Content: "two"},
			},
		},
		{
			name: "empty content is retained",
			data: `{"sources":["empty.js"],"sourcesContent":[""]}`,
			want: []Source{{Path: "empty.js", Content: ""}},
		},
		{name: "empty map", data: `{}`, want: []Source{}},
		{name: "malformed", data: `{`, wantErr: true},
		{name: "null map", data: `null`, wantErr: true},
		{name: "null section", data: `{"sections":[null]}`, wantErr: true},
		{name: "missing section map", data: `{"sections":[{}]}`, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := Parse([]byte(test.data))
			if (err != nil) != test.wantErr {
				t.Fatalf("Parse() error = %v; want error %t", err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Parse() = %#v; want %#v", got, test.want)
			}
		})
	}
}
