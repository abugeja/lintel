package hapsrv

import (
	"strconv"
	"strings"
)

// setupURI builds the X-HM:// payload encoded in a HomeKit pairing QR code.
//
// Layout (45 bits, base-36, 9 characters) followed by the 4-character setup id:
//
//	bits 43-45 version (0) | 39-42 reserved | 31-38 category |
//	27-30 flags (bit 1 = IP) | 0-26 setup code
func setupURI(pin string, setupID string, category int) string {
	code, _ := strconv.ParseUint(strings.ReplaceAll(pin, "-", ""), 10, 64)
	const flagIP = 2
	payload := uint64(category&0xFF)<<31 | uint64(flagIP)<<27 | code&0x7FFFFFF
	s := strings.ToUpper(strconv.FormatUint(payload, 36))
	for len(s) < 9 {
		s = "0" + s
	}
	return "X-HM://" + s + setupID
}
