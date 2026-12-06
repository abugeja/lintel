package opack

import (
	"bytes"
	"encoding/hex"
	"math"
	"reflect"
	"strings"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Vectors cross-checked against pyatv's opack tests and HAP-NodeJS.
func TestMarshalVectors(t *testing.T) {
	cases := []struct {
		name string
		in   any
		hex  string
	}{
		{"nil", nil, "04"},
		{"true", true, "01"},
		{"false", false, "02"},
		{"minus one", -1, "07"},
		{"zero", 0, "08"},
		{"39", 39, "2f"},
		{"40", 40, "30 28"},
		{"-2", -2, "30 fe"},
		{"int16", 0x1ff, "31 ff01"},
		{"int32", 0x1ffffff, "32 ffffff01"},
		{"int64", int64(0x1ffffffff), "33 ffffffff01000000"},
		{"forced int32", Int32(1), "32 01000000"},
		{"forced int64", Int64(5), "33 0500000000000000"},
		{"float64", 1.0, "36 000000000000f03f"},
		{"float32", Float32(1.0), "35 0000803f"},
		{"empty string", "", "40"},
		{"string", "a", "41 61"},
		{"string 32", strings.Repeat("a", 32), "60" + strings.Repeat("61", 32)},
		{"string 33", strings.Repeat("a", 33), "61 21" + strings.Repeat("61", 33)},
		{"string 256", strings.Repeat("a", 256), "62 0001" + strings.Repeat("61", 256)},
		{"empty data", []byte{}, "70"},
		{"data", []byte{0xac}, "71 ac"},
		{"data 33", bytes.Repeat([]byte{1}, 33), "91 21" + strings.Repeat("01", 33)},
		{"empty array", []any{}, "d0"},
		{"array", []any{1, "a", true}, "d3 09 4161 01"},
		{"dict", map[string]any{"a": false}, "e1 4161 02"},
		{"dict sorted", map[string]any{"b": 1, "a": 2}, "e2 4161 0a 4162 09"},
		{"uuid", UUID{0: 0x12, 15: 0x34}, "05 12000000000000000000000000000034"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Marshal(c.in)
			if err != nil {
				t.Fatal(err)
			}
			want := mustHex(t, c.hex)
			if !bytes.Equal(got, want) {
				t.Fatalf("got %x want %x", got, want)
			}
		})
	}
}

func TestLongArrayAndDictUseTerminator(t *testing.T) {
	arr := make([]any, 13)
	for i := range arr {
		arr[i] = i
	}
	b, err := Marshal(arr)
	if err != nil {
		t.Fatal(err)
	}
	if b[0] != tagArrTerm || b[len(b)-1] != tagTerminator {
		t.Fatalf("13-element array should be terminated: %x", b)
	}

	m := map[string]any{}
	for i := range 15 {
		m[string(rune('a'+i))] = i
	}
	b, err = Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if b[0] != tagDictTerm || b[len(b)-1] != tagTerminator {
		t.Fatalf("15-entry dict should be terminated: %x", b)
	}

	back, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.(map[string]any)) != 15 {
		t.Fatalf("round trip lost entries: %v", back)
	}
}

func TestUnmarshalBackReferences(t *testing.T) {
	// ["abc", "abc", 300, 300, "abc"]: strings and sized ints are tracked;
	// 0xA0 refers to "abc", 0xA1 to 300.
	b := mustHex(t, "d5 43616263 a0 312c01 a1 a0")
	v, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{"abc", "abc", int64(300), int64(300), "abc"}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("got %#v want %#v", v, want)
	}
}

func TestUnmarshalUntrackedValuesDoNotShiftIndexes(t *testing.T) {
	// true, 5, "" and empty data are one-byte values and must not be tracked,
	// so 0xA0 still refers to "xy".
	b := mustHex(t, "d6 01 0d 40 70 427879 a0")
	v, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{true, int64(5), "", []byte{}, "xy", "xy"}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("got %#v want %#v", v, want)
	}
}

func TestUnmarshalTerminatedForms(t *testing.T) {
	// terminated array of [1, "a"], terminated dict {"k": 2}, NUL string, terminated data
	b := mustHex(t, "d4 df 09 4161 03 ef 416b 0a 03 6f 68690a00 9f 0102 03")
	v, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{
		[]any{int64(1), "a"},
		map[string]any{"k": int64(2)},
		"hi\n",
		[]byte{1, 2},
	}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("got %#v want %#v", v, want)
	}
}

func TestRoundTrip(t *testing.T) {
	in := map[string]any{
		"protocol": "dataSend",
		"event":    "data",
		"message": map[string]any{
			"streamId": 1,
			"packets": []any{
				map[string]any{
					"data": bytes.Repeat([]byte{0xab}, 70000),
					"metadata": map[string]any{
						"dataType":                "mediaFragment",
						"dataSequenceNumber":      42,
						"isLastDataChunk":         true,
						"dataChunkSequenceNumber": 1,
						"dataTotalSize":           Int64(70000),
					},
				},
			},
		},
		"neg":   int64(math.MinInt64),
		"float": 3.5,
		"when":  Date(1234.5),
		"id":    UUID{1, 2, 3},
		"nil":   nil,
	}
	b, err := Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	// Integers come back as int64.
	norm := normalise(in)
	if !reflect.DeepEqual(out, norm) {
		t.Fatalf("round trip mismatch\n got %#v\nwant %#v", out, norm)
	}
}

func normalise(v any) any {
	switch v := v.(type) {
	case int:
		return int64(v)
	case Int64:
		return int64(v)
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = normalise(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = normalise(e)
		}
		return out
	}
	return v
}

func TestUnmarshalErrors(t *testing.T) {
	bad := map[string]string{
		"empty":            "",
		"invalid tag":      "00",
		"bare terminator":  "03",
		"truncated int32":  "32 0100",
		"truncated str":    "45 6162",
		"bad backref":      "a0",
		"trailing bytes":   "01 01",
		"long length lie":  "93 ffffff7f 00",
		"unterminated arr": "df 01",
		"unknown tag":      "34",
	}
	for name, h := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Unmarshal(mustHex(t, h)); err == nil {
				t.Fatalf("expected error for %s", h)
			}
		})
	}
}

func TestDepthLimit(t *testing.T) {
	b := bytes.Repeat([]byte{0xd1}, maxDepth+1) // 33 nested one-element arrays
	b = append(b, 0x08)
	if _, err := Unmarshal(b); err == nil {
		t.Fatal("expected nesting error")
	}
}

func FuzzUnmarshal(f *testing.F) {
	f.Add(mustHexF("e1 4161 02"))
	f.Add(mustHexF("d5 43616263 a0 312c01 a1 a0"))
	f.Fuzz(func(t *testing.T, b []byte) {
		v, err := Unmarshal(b)
		if err != nil {
			return
		}
		// Anything we can decode we must be able to re-encode and decode again.
		enc, err := Marshal(v)
		if err != nil {
			t.Fatalf("re-encode %#v: %v", v, err)
		}
		if _, err := Unmarshal(enc); err != nil {
			t.Fatalf("decode of re-encoded value failed: %v", err)
		}
	})
}

func mustHexF(s string) []byte {
	b, _ := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	return b
}
