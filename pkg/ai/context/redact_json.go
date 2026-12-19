package context

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/skyhook-io/redact"
)

// RedactJSON hides the secrets in a JSON document. It knows what a field, a
// name/value pair, an argument list and the data of a Secret are, which a
// search in the text cannot tell as well. The fields stay in their order, as
// the first ones are what a reader of a cut document sees. A document without
// secrets is returned as it is. What is not one JSON document is read as text.
//
// keep names the fields that hold no secret though they are called like one, as
// paths without the indexes of lists: hits.matched.token.
func RedactJSON(raw []byte, keep ...string) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return []byte(redact.Text(string(raw)))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return []byte(redact.Text(string(raw)))
	}
	clean, err := redact.Object(doc)
	if err != nil { // too deep
		return redactDocumentText(raw)
	}
	if reflect.DeepEqual(clean, doc) {
		return raw
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out bytes.Buffer
	changed, err := writeInOrder(&out, dec, clean, "", keep)
	if err != nil {
		return redactDocumentText(raw)
	}
	if !changed {
		return raw
	}
	return out.Bytes()
}

// redactDocumentText is for a document that cannot be read as an object. It
// stays a valid document.
func redactDocumentText(raw []byte) []byte {
	if text := []byte(redact.Text(string(raw))); json.Valid(text) {
		return text
	}
	return []byte(`"` + HiddenValue + `"`)
}

// writeInOrder writes clean, the redacted copy of the next value of dec, with
// its fields in the order they have in dec, and reports whether they differ.
func writeInOrder(out *bytes.Buffer, dec *json.Decoder, clean any, path string, keep []string) (changed bool, err error) {
	token, err := dec.Token()
	if err != nil {
		return false, err
	}
	switch token {
	case json.Delim('{'):
		fields, isObject := clean.(map[string]any)
		out.WriteByte('{')
		for first := true; dec.More(); first = false {
			key, err := dec.Token()
			if err != nil {
				return false, err
			}
			name, _ := key.(string)
			if !first {
				out.WriteByte(',')
			}
			if err := writeJSON(out, name); err != nil {
				return false, err
			}
			out.WriteByte(':')
			fieldChanged, err := writeInOrder(out, dec, fields[name], strings.TrimPrefix(path+"."+name, "."), keep)
			if err != nil {
				return false, err
			}
			changed = changed || fieldChanged
		}
		out.WriteByte('}')
		if !isObject {
			return false, errors.New("the redacted copy has another shape")
		}
	case json.Delim('['):
		items, isList := clean.([]any)
		out.WriteByte('[')
		i := 0
		for ; dec.More(); i++ {
			if i >= len(items) {
				return false, errors.New("the redacted copy has another shape")
			}
			if i > 0 {
				out.WriteByte(',')
			}
			itemChanged, err := writeInOrder(out, dec, items[i], path, keep)
			if err != nil {
				return false, err
			}
			changed = changed || itemChanged
		}
		out.WriteByte(']')
		if !isList || i != len(items) {
			return false, errors.New("the redacted copy has another shape")
		}
	default:
		if n, ok := token.(json.Number); ok && len(n) < 4 || slices.Contains(keep, path) {
			// A count, as in {"AccessToken": 3}, or an exception.
			clean = token
		}
		return token != clean, writeJSON(out, clean)
	}
	_, err = dec.Token() // the closing bracket
	return changed, err
}

func writeJSON(out *bytes.Buffer, v any) error {
	b, err := json.Marshal(v)
	out.Write(b)
	return err
}
