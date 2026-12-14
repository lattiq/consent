package jcs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCanonicalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "RFC 8785 3.2.3 key ordering",
			in:   `{"\u20ac": "Euro Sign", "\r": "Carriage Return", "\u000a": "Newline", "1": "One", "\u0080": "Control\u007f", "\ud83d\ude02": "Smiley", "\u00f6": "Latin Small Letter O With Diaeresis", "\ufb33": "Hebrew Letter Dalet With Dagesh", "</script>": "Browser Challenge"}`,
			want: "{\"\\n\":\"Newline\",\"\\r\":\"Carriage Return\",\"1\":\"One\",\"</script>\":\"Browser Challenge\",\"\u0080\":\"Control\u007f\",\"\u00f6\":\"Latin Small Letter O With Diaeresis\",\"\u20ac\":\"Euro Sign\",\"\U0001F602\":\"Smiley\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}",
		},
		{
			name: "RFC 8785 string escaping",
			in:   `{"numbers":[1,-5,0,9007199254740991],"string":"\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/","literals":[null,true,false]}`,
			want: `{"literals":[null,true,false],"numbers":[1,-5,0,9007199254740991],"string":"€$\u000f\nA'B\"\\\\\"/"}`,
		},
		{
			name: "whitespace and nesting",
			in:   `{ "b" : [ 1 , { "z" : null , "a" : true } ] , "a" : "x" }`,
			want: `{"a":"x","b":[1,{"a":true,"z":null}]}`,
		},
		{
			name: "shared prefix sorts shorter first",
			in:   `{"ab":1,"a\u0000":2,"a":3}`,
			want: `{"a":3,"a\u0000":2,"ab":1}`,
		},
		{name: "empty containers", in: `{"b":{},"a":[]}`, want: `{"a":[],"b":{}}`},
		{name: "negative zero", in: `-0`, want: `0`},
		{name: "max safe integer", in: `9007199254740991`, want: `9007199254740991`},
		{name: "min safe integer", in: `-9007199254740991`, want: `-9007199254740991`},
		{name: "top-level string", in: ` "a/b" `, want: `"a/b"`},
		{name: "top-level null", in: `null`, want: `null`},
		{name: "literal separators and DEL", in: "\"\u007f\u0080\u2028\u2029\"", want: "\"\u007f\u0080\u2028\u2029\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Canonicalize([]byte(tt.in))
			if err != nil {
				t.Fatalf("Canonicalize: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("got  %s\nwant %s", got, tt.want)
			}
			again, err := Canonicalize(got)
			if err != nil {
				t.Fatalf("Canonicalize(canonical): %v", err)
			}
			if string(again) != string(got) {
				t.Fatalf("not idempotent: %s then %s", got, again)
			}
		})
	}
}

func TestControlCharacters(t *testing.T) {
	t.Parallel()
	short := map[rune]string{'\b': `\b`, '\f': `\f`, '\n': `\n`, '\r': `\r`, '\t': `\t`}
	for r := rune(0); r < 0x20; r++ {
		want, ok := short[r]
		if !ok {
			want = fmt.Sprintf(`\u%04x`, r)
		}
		got, err := Canonicalize([]byte(fmt.Sprintf(`"\u%04X"`, r)))
		if err != nil {
			t.Fatalf("U+%04X: %v", r, err)
		}
		if string(got) != `"`+want+`"` {
			t.Errorf("U+%04X: got %s, want %q", r, got, want)
		}
	}
}

func TestCanonicalizeQuoteAndBackslash(t *testing.T) {
	t.Parallel()
	got, err := Canonicalize([]byte(`"\"\\"`))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `"\"\\"` {
		t.Fatalf("got %s", got)
	}
}

func TestNumbers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		wantErr error
	}{
		{"1.0", ErrFloat},
		{"1e2", ErrFloat},
		{"-0.5", ErrFloat},
		{"1E-2", ErrFloat},
		{"9007199254740992", ErrRange},
		{"-9007199254740992", ErrRange},
		{"99999999999999999999", ErrRange},
		{"[1,2.5]", ErrFloat},
		{`{"a":[1e3]}`, ErrFloat},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if _, err := Canonicalize([]byte(tt.in)); !errors.Is(err, tt.wantErr) {
				t.Fatalf("got %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestCanonicalizeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
	}{
		{"duplicate key", `{"a":1,"a":2}`},
		{"duplicate key after escape", `{"a":1,"\u0061":2}`},
		{"nested duplicate key", `{"x":{"a":1,"a":1}}`},
		{"invalid json", `{"a":}`},
		{"unterminated object", `{"a":1`},
		{"unterminated array", `[1,2`},
		{"trailing garbage", `{"a":1} x`},
		{"second value", `1 2`},
		{"stray closer", `1 }`},
		{"empty", ``},
		{"whitespace only", " \n"},
		{"invalid utf-8", "\"\xff\""},
		{"invalid utf-8 key", "{\"\xc3\":1}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := Canonicalize([]byte(tt.in)); err == nil {
				t.Fatalf("got %s, want error", got)
			}
		})
	}
}

func TestMarshal(t *testing.T) {
	t.Parallel()
	type doc struct {
		Name  string         `json:"name"`
		Count int            `json:"count"`
		OK    bool           `json:"ok"`
		Skip  string         `json:"skip,omitempty"`
		Extra map[string]any `json:"extra"`
	}
	v := doc{
		Name:  "a<b>&c",
		Count: 3,
		OK:    true,
		Extra: map[string]any{"z": nil, "m": []int{2, 1}, "a": map[string]any{"y": 1, "x": "é"}},
	}
	want := `{"count":3,"extra":{"a":{"x":"é","y":1},"m":[2,1],"z":null},"name":"a<b>&c","ok":true}`

	got, err := Marshal(v)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	viaCanonicalize, err := Canonicalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(viaCanonicalize) != string(got) {
		t.Fatalf("Marshal and Canonicalize differ: %s vs %s", got, viaCanonicalize)
	}
}

func TestMarshalNumbers(t *testing.T) {
	t.Parallel()
	if _, err := Marshal(map[string]any{"v": 1.5}); !errors.Is(err, ErrFloat) {
		t.Fatalf("1.5: got %v, want ErrFloat", err)
	}
	if _, err := Marshal(map[string]any{"v": 1e21}); !errors.Is(err, ErrFloat) {
		t.Fatalf("1e21: got %v, want ErrFloat", err)
	}
	got, err := Marshal(map[string]any{"v": float64(5)})
	if err != nil {
		t.Fatalf("5.0: %v", err)
	}
	if string(got) != `{"v":5}` {
		t.Fatalf("got %s", got)
	}
	if _, err := Marshal(int64(1) << 53); !errors.Is(err, ErrRange) {
		t.Fatalf("2^53: got %v, want ErrRange", err)
	}
}

func TestMarshalRawMessage(t *testing.T) {
	t.Parallel()
	got, err := Marshal(json.RawMessage(` { "b" : 1 , "a" : [ true ] } `))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":[true],"b":1}` {
		t.Fatalf("got %s", got)
	}
	nested, err := Marshal(map[string]any{"z": json.RawMessage(`{"d":1,"c":2}`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(nested) != `{"z":{"c":2,"d":1}}` {
		t.Fatalf("got %s", nested)
	}
}

func TestMarshalUnsupported(t *testing.T) {
	t.Parallel()
	if _, err := Marshal(make(chan int)); err == nil {
		t.Fatal("want error for channel")
	}
}

func TestOutputHasNoTrailingNewline(t *testing.T) {
	t.Parallel()
	got, err := Marshal(map[string]string{"a": "b"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(string(got), "\n") {
		t.Fatalf("trailing newline in %q", got)
	}
}
