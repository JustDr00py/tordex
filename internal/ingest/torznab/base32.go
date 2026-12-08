package torznab

import (
	"encoding/base32"
	"strings"
)

func base32Decode(s string) ([]byte, error) {
	return base32.StdEncoding.DecodeString(strings.ToUpper(s))
}
