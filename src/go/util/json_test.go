package util_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"phenix/util"
)

func TestDecodeJSONStrict(t *testing.T) {
	type value struct {
		Name string `json:"name"`
	}

	long := `{"name":"` + strings.Repeat("b", 70) + `"}`

	for _, tt := range []struct {
		name     string
		input    string
		trailing bool
		fails    bool
		// message is the whole error text, where the test checks it.
		message string
		want    value
	}{
		{name: "one object", input: `{"name":"a"}`, want: value{Name: "a"}},
		{name: "surrounding space", input: " {\"name\":\"a\"} \n", want: value{Name: "a"}},
		{name: "Unicode", input: `{"name":"día é 🚀"}`, want: value{Name: "día é 🚀"}},
		{
			name: "a second object", input: `{"name":"a"} {"name":"b"}`, trailing: true, fails: true,
			message: `unexpected trailing content: {"name":"b"}`,
		},
		{
			name: "a long second object", input: `{"name":"a"}` + long, trailing: true, fails: true,
			message: "unexpected trailing content: " + long[:64] + "...",
		},
		{name: "a closing brace", input: `{"name":"a"}}`, trailing: true, fails: true},
		{name: "a closing bracket", input: `{"name":"a"}]`, trailing: true, fails: true},
		{name: "trailing text", input: `{"name":"a"} nope`, trailing: true, fails: true},
		{name: "a truncated second object", input: `{"name":"a"} {"name"`, trailing: true, fails: true},
		{name: "an unknown field", input: `{"name":"a","other":1}`, fails: true, message: `json: unknown field "other"`},
		{name: "a field two times", input: `{"name":"a","name":"b"}`, fails: true},
		{name: "a field in two cases", input: `{"name":"a","NAME":"b"}`, fails: true},
		{name: "a truncated object", input: `{"name":"a"`, fails: true, message: "unexpected EOF"},
		{name: "a wrong type", input: `{"name":1}`, fails: true},
		{name: "empty", input: ``, fails: true, message: "EOF"},
		{name: "only space", input: " \n\t", fails: true, message: "EOF"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got value

			err := util.DecodeJSONStrict(strings.NewReader(tt.input), &got)

			switch {
			case (err != nil) != tt.fails:
				t.Errorf("DecodeJSONStrict(%q) error = %v, want failure %t", tt.input, err, tt.fails)
			case errors.Is(err, util.ErrTrailingJSON) != tt.trailing:
				t.Errorf("DecodeJSONStrict(%q) error = %v, want trailing content %t", tt.input, err, tt.trailing)
			case tt.message != "" && err.Error() != tt.message:
				t.Errorf("DecodeJSONStrict(%q) error = %q, want %q", tt.input, err, tt.message)
			case err == nil:
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("DecodeJSONStrict(%q) mismatch (-want +got):\n%s", tt.input, diff)
				}
			}
		})
	}

	// Other errors are the decoder's own, not wrapped.
	err := util.DecodeJSONStrict(strings.NewReader(`{"name":"a"`), new(value))
	if err != io.ErrUnexpectedEOF { //nolint:errorlint // checks it is not wrapped
		t.Errorf("DecodeJSONStrict(truncated) error = %#v, want io.ErrUnexpectedEOF itself", err)
	}
}

func TestUnmarshalJSON(t *testing.T) {
	type value struct {
		Name   string         `json:"name"`
		Values map[string]any `json:"values"`
	}

	for _, tt := range []struct {
		name  string
		input string
		fails bool
		// duplicate is whether the error names a repeated name.
		duplicate bool
		want      value
	}{
		{name: "an unknown field", input: `{"name":"a","other":1}`, want: value{Name: "a"}},
		{name: "a field in another case", input: `{"NAME":"a"}`, want: value{Name: "a"}},
		{
			name: "map keys in two cases", input: `{"values":{"a":1,"A":2}}`,
			want: value{Values: map[string]any{"a": 1.0, "A": 2.0}},
		},
		{name: "a field two times", input: `{"name":"a","name":"b"}`, fails: true, duplicate: true},
		{name: "a deep key two times", input: `{"values":{"a":[{"b":1,"b":2}]}}`, fails: true, duplicate: true},
		{name: "an unknown field two times", input: `{"other":1,"other":2}`, fails: true, duplicate: true},
		{name: "a field in two cases", input: `{"name":"a","NAME":"b"}`, fails: true},
		{name: "a second value", input: `{} {}`, fails: true},
		{name: "empty", input: ``, fails: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got value

			err := util.UnmarshalJSON([]byte(tt.input), &got)

			switch {
			case (err != nil) != tt.fails:
				t.Errorf("UnmarshalJSON(%q) error = %v, want failure %t", tt.input, err, tt.fails)
			case errors.Is(err, jsontext.ErrDuplicateName) != tt.duplicate:
				t.Errorf("UnmarshalJSON(%q) error = %v, want a duplicate name %t", tt.input, err, tt.duplicate)
			case err == nil:
				if diff := cmp.Diff(tt.want, got); diff != "" {
					t.Errorf("UnmarshalJSON(%q) mismatch (-want +got):\n%s", tt.input, diff)
				}
			}
		})
	}
}

func TestDecodeJSON(t *testing.T) {
	type value struct {
		Name string `json:"name"`
	}

	for _, tt := range []struct {
		name    string
		input   string
		want    value
		wantErr error
	}{
		{name: "an unknown field", input: `{"name":"a","other":1}`, want: value{Name: "a"}},
		{name: "a field two times", input: `{"name":"a","name":"b"}`, wantErr: jsontext.ErrDuplicateName},
		{name: "a second value", input: `{"name":"a"} {}`, wantErr: util.ErrTrailingJSON},
		{name: "a closing brace", input: `{"name":"a"}}`, wantErr: util.ErrTrailingJSON},
		{name: "empty", input: ``, wantErr: io.EOF},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got value

			err := util.DecodeJSON(strings.NewReader(tt.input), &got)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("DecodeJSON(%q) error = %v, want %v", tt.input, err, tt.wantErr)
			}

			if err != nil {
				return
			}

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("DecodeJSON(%q) mismatch (-want +got):\n%s", tt.input, diff)
			}
		})
	}
}

// FuzzUnmarshalJSON checks that UnmarshalJSON accepts what [json.Unmarshal]
// accepts, but for a repeated name, and that both decode the same value.
func FuzzUnmarshalJSON(f *testing.F) {
	for _, seed := range []string{`{"a":[1,2.5,"x"]}`, ` null `, `{"a":1}}`, `{"a":1,"a":2}`, `"\ud800"`, `[`, ``} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, input []byte) {
		var got, want any

		err := util.UnmarshalJSON(input, &got)
		wantErr := json.Unmarshal(input, &want)

		unique := jsontext.Value(input).IsValid(jsontext.AllowInvalidUTF8(true))
		if (err == nil) != (wantErr == nil && unique) {
			t.Fatalf("UnmarshalJSON(%q) error = %v, but json.Unmarshal error = %v and jsontext.Value.IsValid = %t",
				input, err, wantErr, unique)
		}

		if err != nil {
			return
		}

		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("UnmarshalJSON(%q) differs from json.Unmarshal (-want +got):\n%s", input, diff)
		}
	})
}

// FuzzDecodeJSONStrict checks that DecodeJSONStrict accepts exactly the input
// that holds one JSON value with no repeated name, and that it decodes that
// value as it is.
func FuzzDecodeJSONStrict(f *testing.F) {
	for _, seed := range []string{`{"a":[1,2.5,"x"]}`, ` null `, `{"a":1}}`, `{"a":1,"a":2}`, `1 2`, `"\ud800"`, `[`} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, input []byte) {
		var raw json.RawMessage

		err := util.DecodeJSONStrict(bytes.NewReader(input), &raw)
		if valid := jsontext.Value(input).IsValid(jsontext.AllowInvalidUTF8(true)); (err == nil) != valid {
			t.Fatalf("DecodeJSONStrict(%q) error = %v, but jsontext.Value.IsValid = %t", input, err, valid)
		}

		if err != nil {
			return
		}

		if want := bytes.Trim(input, " \t\r\n"); !bytes.Equal(raw, want) {
			t.Errorf("DecodeJSONStrict(%q) = %q, want the value %q", input, raw, want)
		}

		var again json.RawMessage
		if err := util.DecodeJSONStrict(bytes.NewReader(raw), &again); err != nil || !bytes.Equal(again, raw) {
			t.Errorf("DecodeJSONStrict(%q), the value it decoded, = %q, %v, want it again", raw, again, err)
		}
	})
}
