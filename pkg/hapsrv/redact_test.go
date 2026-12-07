package hapsrv

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestDebugLogRedactsValues(t *testing.T) {
	key := bytes.Repeat([]byte{0xC3}, 32)
	salt := bytes.Repeat([]byte{0x5A}, 14)
	tlv := tlvEncode(tlvItem{1, key}, tlvItem{2, salt}, tlvItem{3, bytes.Repeat([]byte{7}, 300)})
	b64 := base64.StdEncoding.EncodeToString(tlv)
	val, _ := json.Marshal(b64)

	got := redactValue(val)
	if got != "tlv[1:32 2:14 3:300]" {
		t.Fatalf("redactValue = %q", got)
	}
	body, _ := json.Marshal(map[string]any{"characteristics": []map[string]any{
		{"aid": 1, "iid": 9, "value": b64},
		{"aid": 1, "iid": 10, "value": true},
		{"aid": 1, "iid": 11, "value": 42},
		{"aid": 1, "iid": 12, "value": "Front Camera"},
		{"aid": 1, "iid": 13, "status": -70402},
	}})
	gotBody := redactBody(body)
	if want := "{9=tlv[1:32 2:14 3:300], 10=true, 11=42, 12=<string, 12 chars>, 13=-(status -70402)}"; gotBody != want {
		t.Fatalf("redactBody = %q, want %q", gotBody, want)
	}
	for _, out := range []string{got, gotBody} {
		for _, secret := range []string{b64[:16], hex.EncodeToString(key)[:16], "Front Camera"} {
			if strings.Contains(out, secret) {
				t.Fatalf("%q leaks %q", out, secret)
			}
		}
	}
}
