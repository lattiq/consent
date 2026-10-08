package consent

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

const maxSafeInt = 1<<53 - 1

type jcsMember struct {
	key   string
	units []uint16
	val   any
}

type jcsObject []jcsMember

// canonicalize returns the RFC 8785 form of data restricted to the value set the
// server writes: objects, arrays, strings, booleans, null and integers within
// +-(2^53-1). Floats, larger integers and duplicate keys are errors, since the
// server never produces them and a document containing them cannot be verified.
func canonicalize(data []byte) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := jcsDecode(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after top-level value")
	}
	var out bytes.Buffer
	jcsWrite(&out, v)
	return out.Bytes(), nil
}

func jcsDecode(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			return jcsDecodeObject(dec)
		}
		arr := []any{}
		for dec.More() {
			v, err := jcsDecode(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err := dec.Token()
		return arr, err
	case json.Number:
		return jcsInteger(t)
	default:
		return t, nil
	}
}

func jcsDecodeObject(dec *json.Decoder) (jcsObject, error) {
	var obj jcsObject
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k := tok.(string)
		if seen[k] {
			return nil, fmt.Errorf("duplicate key %q", k)
		}
		seen[k] = true
		v, err := jcsDecode(dec)
		if err != nil {
			return nil, err
		}
		obj = append(obj, jcsMember{k, utf16.Encode([]rune(k)), v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	slices.SortFunc(obj, func(a, b jcsMember) int { return slices.Compare(a.units, b.units) })
	return obj, nil
}

func jcsInteger(n json.Number) (int64, error) {
	if strings.ContainsAny(string(n), ".eE") {
		return 0, fmt.Errorf("non-integer number %s", n)
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil || i > maxSafeInt || i < -maxSafeInt {
		return 0, fmt.Errorf("integer %s outside the 2^53 safe range", n)
	}
	return i, nil
}

func jcsWrite(out *bytes.Buffer, v any) {
	switch t := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(t))
	case int64:
		out.WriteString(strconv.FormatInt(t, 10))
	case string:
		jcsString(out, t)
	case []any:
		out.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				out.WriteByte(',')
			}
			jcsWrite(out, e)
		}
		out.WriteByte(']')
	case jcsObject:
		out.WriteByte('{')
		for i, m := range t {
			if i > 0 {
				out.WriteByte(',')
			}
			jcsString(out, m.key)
			out.WriteByte(':')
			jcsWrite(out, m.val)
		}
		out.WriteByte('}')
	}
}

// jcsString escapes per RFC 8785 section 3.2.2.2: the short forms for quote,
// backslash and \b \f \n \r \t, \u00xx for other control characters, everything
// else as raw UTF-8.
func jcsString(out *bytes.Buffer, s string) {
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
