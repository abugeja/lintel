# pkg/opack

Apple's OPACK binary encoding, used for HomeKit Data Stream messages. Part of [Lintel](../../README.md).

Apple does not document OPACK. This implementation follows HAP-NodeJS (`DataStreamParser.ts`) and
pyatv (`opack.py`), which agree on every detail used here.

| Entry point | Does |
|---|---|
| `Marshal(v)` | encodes; dictionary keys are sorted so output is deterministic; never emits back-references |
| `Unmarshal(b)` | decodes one value; trailing bytes are an error; back-references supported; nesting is limited to 32 levels |
| `Date`, `UUID` | OPACK date (seconds since 2001-01-01 UTC) and 16-byte UUID |
| `Int8`, `Int16`, `Int32`, `Int64`, `Float32` | wrap a number to pin its width on the wire (plain integers use the smallest form) |

Decoded types: `bool`, `nil`, `int64`, `float64`, `Date`, `UUID`, `string`, `[]byte`, `[]any`,
`map[string]any`.

`FuzzUnmarshal` fuzzes the decoder: `go test -fuzz FuzzUnmarshal ./pkg/opack`.
