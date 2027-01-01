package redaction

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
	if fieldsIn(raw) != countFields(doc) {
		// A field is there twice, and doc has only the last. In a text, the
		// library reads each.
		return []byte(redact.Text(string(raw)))
	}
	clean, err := redact.Object(doc)
	if err != nil {
		return []byte(uncheckedDocument)
	}
	if reflect.DeepEqual(clean, doc) {
		return raw
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out bytes.Buffer
	changed, err := writeInOrder(&out, dec, clean, "", keep)
	if err != nil { // only the order of the fields is lost
		if out, err := json.Marshal(clean); err == nil {
			return out
		}
		return []byte(uncheckedDocument)
	}
	if !changed {
		return raw
	}
	return out.Bytes()
}

// fieldsIn counts the fields in a JSON document, by their colons.
func fieldsIn(raw []byte) int {
	n, quoted := 0, false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case c == ':' && !quoted:
			n++
		}
	}
	return n
}

func countFields(v any) int {
	n := 0
	switch v := v.(type) {
	case map[string]any:
		n = len(v)
		for _, item := range v {
			n += countFields(item)
		}
	case []any:
		for _, item := range v {
			n += countFields(item)
		}
	}
	return n
}

// uncheckedDocument stands for a document that is nested too deeply to tell what
// its fields are.
const uncheckedDocument = `{"error":"Radar withheld this result: it is nested too deeply to check it for secrets"}`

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

// RedactToolArgs is RedactJSON for the arguments of a tool call, which may hold
// a patch. There the name of a value is the end of its path, and the kind of the
// object is an argument.
func RedactToolArgs(raw []byte) []byte {
	var args map[string]any
	if decodeJSON(raw, &args) != nil {
		return RedactJSON(raw)
	}
	text, _ := args["patch"].(string)
	var patch any
	if text == "" || decodeJSON([]byte(text), &patch) != nil {
		return RedactJSON(raw)
	}
	kind, _ := args["kind"].(string)
	secret := strings.EqualFold(kind, "secret") || strings.EqualFold(kind, "secrets")
	RedactCloudInit(patch)
	switch patch := patch.(type) {
	case map[string]any:
		if secret {
			redactAllStringsAt(patch, "data")
			redactAllStringsAt(patch, "stringData")
		}
	case []any:
		for _, item := range patch {
			op, _ := item.(map[string]any)
			value, ok := op["value"]
			if !ok {
				continue
			}
			path, _ := op["path"].(string)
			if object, ok := value.(map[string]any); ok && secret {
				redactAllStringsAt(object, "data")
				redactAllStringsAt(object, "stringData")
			}
			if secret && (strings.HasPrefix(path, "/data") || strings.HasPrefix(path, "/stringData")) ||
				strings.Contains(path, "/env/") && strings.HasSuffix(path, "/value") {
				op["value"] = HiddenValue
				continue
			}
			segments := strings.Split(path, "/")
			for len(segments) > 1 && strings.Trim(segments[len(segments)-1], "-0123456789") == "" {
				segments = segments[:len(segments)-1] // an index, in the list that has the name
			}
			name := strings.NewReplacer("~1", "/", "~0", "~").Replace(segments[len(segments)-1])
			field := map[string]any{name: value}
			RedactObject(field)
			op["value"] = field[name]
		}
	}
	clean, err := json.Marshal(patch)
	if err != nil {
		return RedactJSON(raw)
	}
	args["patch"] = string(clean)
	out, err := json.Marshal(args)
	if err != nil {
		return RedactJSON(raw)
	}
	return RedactJSON(out)
}

// decodeJSON is json.Unmarshal that keeps large numbers as they are.
func decodeJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(v)
}
