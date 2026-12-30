package util

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

// ErrTrailingJSON is returned, wrapped, by [DecodeJSON] and [DecodeJSONStrict]
// for input that carries more than one JSON value.
var ErrTrailingJSON = errors.New("unexpected trailing content")

// UnmarshalJSON decodes data into target as [json.Unmarshal] does, but it
// refuses an object that has the same name two times. The error wraps
// [jsontext.ErrDuplicateName] and says which name it is and where. Names that
// differ only in case are also the same name when they set the same struct
// field. That error is of another type, does not say which name it is or where,
// and leaves target partly filled. Any other error is that of
// [json.Unmarshal].
func UnmarshalJSON(data []byte, target any) error {
	return unmarshalJSON(data, target, false)
}

// DecodeJSON decodes exactly one JSON value from reader into target, and
// refuses the same names as [UnmarshalJSON]. It also refuses anything after the
// value except white space, with an error that wraps [ErrTrailingJSON]. This
// includes a second value, or a stray '}' or ']', which [json.Decoder.More]
// misses at the top level. Any other error is the error of the decoder or of
// reader, unwrapped. When reader fails after only white space, for example at
// a size limit, the error is that of reader. When reader fails inside other
// content after the value, the error can be either one.
func DecodeJSON(reader io.Reader, target any) error {
	return decodeJSON(reader, target, false)
}

// DecodeJSONStrict is [DecodeJSON], but it also refuses unknown fields.
func DecodeJSONStrict(reader io.Reader, target any) error {
	return decodeJSON(reader, target, true)
}

func decodeJSON(reader io.Reader, target any, refuseUnknown bool) error {
	decoder := json.NewDecoder(reader)

	var value json.RawMessage

	if err := decoder.Decode(&value); err != nil {
		return err //nolint:wrapcheck // callers word the error themselves
	}

	if err := unmarshalJSON(value, target, refuseUnknown); err != nil {
		return err
	}

	var trailing json.RawMessage

	switch err := decoder.Decode(&trailing); {
	case errors.Is(err, io.EOF):
		return nil
	case err == nil:
		const limit = 64

		if len(trailing) > limit {
			trailing = append(trailing[:limit:limit], "..."...)
		}

		return fmt.Errorf("%w: %s", ErrTrailingJSON, trailing)
	case isContentError(err, decoder):
		return fmt.Errorf("%w: %w", ErrTrailingJSON, err)
	default:
		return err //nolint:wrapcheck // callers word the error themselves
	}
}

// isContentError reports whether err, which decoder just returned, is about the
// text that it read, and not an error of its reader. [io.ErrUnexpectedEOF] can
// be both: it is about the text only when decoder has more than white space left.
func isContentError(err error, decoder *json.Decoder) bool {
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}

	rest, _ := io.ReadAll(decoder.Buffered())

	return errors.Is(err, io.ErrUnexpectedEOF) && len(bytes.Trim(rest, " \t\r\n")) > 0
}

func unmarshalJSON(data []byte, target any, refuseUnknown bool) error {
	err := jsonv2.Unmarshal(
		data, target,
		json.DefaultOptionsV1(), jsontext.AllowDuplicateNames(false), jsonv2.RejectUnknownMembers(refuseUnknown),
	)
	if err == nil {
		return nil
	}

	// With the v1 options, the error of a duplicate name does not say which name it is.
	named := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowInvalidUTF8(true)).SkipValue()
	if errors.Is(named, jsontext.ErrDuplicateName) {
		return named //nolint:wrapcheck // callers word the error themselves
	}

	return err //nolint:wrapcheck // callers word the error themselves
}
