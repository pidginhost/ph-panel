package methods

import (
	"encoding/json"
	"strings"
)

func rawJSONIsNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}
