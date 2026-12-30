package scorch

import (
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"phenix/api/scorch/scorchmd"
)

// ParseReplacements reads a value as JSON when it is JSON, and as text when it is not, also when a name is there two
// times in the text. It refuses JSON that repeats a name, with an error that has the key and the name but no value.
func TestParseReplacements(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		items   []string
		want    scorchmd.ResolvedReplacements
		wantErr error
		parts   []string // of the error
	}{
		"none":      {},
		"text":      {items: []string{"k=a b", "e="}, want: scorchmd.ResolvedReplacements{"k": "a b", "e": ""}},
		"JSON":      {items: []string{`k={"a":[1]}`}, want: scorchmd.ResolvedReplacements{"k": map[string]any{"a": []any{1.0}}}},
		"two cases": {items: []string{`k={"a":1,"A":2}`}, want: scorchmd.ResolvedReplacements{"k": map[string]any{"a": 1.0, "A": 2.0}}},
		"not JSON":  {items: []string{`k={"a":1,`}, want: scorchmd.ResolvedReplacements{"k": `{"a":1,`}},
		"not JSON, with a repeated name": {
			items: []string{`k={"a":1,"a":2`, `n={"a":1,"a":2} x`},
			want:  scorchmd.ResolvedReplacements{"k": `{"a":1,"a":2`, "n": `{"a":1,"a":2} x`},
		},
		"no value": {items: []string{"k"}, wantErr: ErrBadReplacement},
		"a repeated name": {
			items: []string{"x=1", `k={"a":"secret","a":"secret"}`}, wantErr: jsontext.ErrDuplicateName,
			parts: []string{`replace "k"`, `duplicate object member name "a"`},
		},
		"a deep repeated name": {
			items: []string{`k=[{"b":{"a":"secret","a":"secret"}}]`}, wantErr: jsontext.ErrDuplicateName,
			parts: []string{`replace "k"`, `duplicate object member name "a"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseReplacements(tt.items)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ParseReplacements(%q) = %v, error %v, want error %v", tt.items, got, err, tt.wantErr)
			}

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ParseReplacements(%q) mismatch (-want +got):\n%s", tt.items, diff)
			}

			for _, part := range tt.parts {
				if !strings.Contains(err.Error(), part) || strings.Contains(err.Error(), "secret") {
					t.Errorf("ParseReplacements(%q) error = %q, want one with %q and no value", tt.items, err, part)
				}
			}
		})
	}
}
