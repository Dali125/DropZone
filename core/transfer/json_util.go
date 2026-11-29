package transfer

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
)

func unmarshalJSON(raw json.RawMessage, dst any) error {
	return json.Unmarshal(raw, dst)
}

func newMsgID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
