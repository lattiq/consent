// Package jcs canonicalises JSON per RFC 8785 for the value set this system
// writes: objects, arrays, strings, integers (int, int64, json.Number without
// fraction or exponent), booleans and null. Any float is an error, which keeps
// the canonical form reproducible from Postgres jsonb.
package jcs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxSafeInt is the largest integer every IEEE 754 double represents exactly.
const maxSafeInt = 1<<53 - 1

// ErrFloat is returned for a non-integer number.
var ErrFloat = errors.New("jcs: non-integer number not allowed")

// ErrRange is returned for an integer outside [-(2^53-1), 2^53-1].
var ErrRange = errors.New("jcs: integer outside the 2^53 safe range")

// member is one object entry; units is the key as UTF-16 code units, the
// sort key RFC 8785 section 3.2.3 prescribes.
type member struct {
	key   string
	units []uint16
	val   any
}

// object is a parsed JSON object. It is a slice, not a map, so that
// duplicate keys survive until they are rejected.
type object []member

// Marshal returns the canonical UTF-8 encoding of v. v is any value
// encoding/json can marshal, or already-encoded JSON as json.RawMessage.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("jcs: %w", err)
	}
	return Canonicalize(buf.Bytes())
}

// Canonicalize re-encodes already-encoded JSON.
func Canonicalize(data []byte) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("jcs: input is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("jcs: data after top-level value")
	}
	var out bytes.Buffer
	writeValue(&out, v)
	return out.Bytes(), nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("jcs: %w", err)
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			return decodeObject(dec)
		}
		return decodeArray(dec)
	case json.Number:
		return parseInteger(t)
	default:
		return t, nil
	}
}

func decodeObject(dec *json.Decoder) (object, error) {
	var obj object
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("jcs: %w", err)
		}
		key := tok.(string)
		if seen[key] {
			return nil, fmt.Errorf("jcs: duplicate key %q", key)
		}
		seen[key] = true
		val, err := decodeValue(dec)
		if err != nil {
			return nil, err
		}
		obj = append(obj, member{key, utf16.Encode([]rune(key)), val})
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("jcs: %w", err)
	}
	slices.SortFunc(obj, func(a, b member) int { return slices.Compare(a.units, b.units) })
	return obj, nil
}

func decodeArray(dec *json.Decoder) ([]any, error) {
	arr := []any{}
	for dec.More() {
		val, err := decodeValue(dec)
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("jcs: %w", err)
	}
	return arr, nil
}

// parseInteger accepts only integers within the safe range.
func parseInteger(n json.Number) (int64, error) {
	if strings.ContainsAny(string(n), ".eE") {
		return 0, ErrFloat
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange), i > maxSafeInt, i < -maxSafeInt:
		return 0, ErrRange
	case err != nil:
		return 0, fmt.Errorf("jcs: %w", err)
	}
	return i, nil
}

func writeValue(out *bytes.Buffer, v any) {
	switch t := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(t))
	case int64:
		out.WriteString(strconv.FormatInt(t, 10))
	case string:
		writeString(out, t)
	case []any:
		out.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				out.WriteByte(',')
			}
			writeValue(out, e)
		}
		out.WriteByte(']')
	case object:
		out.WriteByte('{')
		for i, m := range t {
			if i > 0 {
				out.WriteByte(',')
			}
			writeString(out, m.key)
			out.WriteByte(':')
			writeValue(out, m.val)
		}
		out.WriteByte('}')
	}
}

// writeString escapes per RFC 8785 section 3.2.2.2: the two-character forms
// for quote, backslash and \b \f \n \r \t, \u00xx for other control
// characters, and literal UTF-8 for everything else.
func writeString(out *bytes.Buffer, s string) {
	out.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			out.WriteByte('\\')
			out.WriteRune(r)
		case r == '\b':
			out.WriteString(`\b`)
		case r == '\f':
			out.WriteString(`\f`)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(out, `\u%04x`, r)
		default:
			out.WriteRune(r)
		}
	}
	out.WriteByte('"')
}
