package transfer

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"sync/atomic"
)

func unmarshalJSON(raw json.RawMessage, dst any) error {
	return json.Unmarshal(raw, dst)
}

// msgIDPrefix is generated once per process. A monotonic counter is enough for
// per-session uniqueness and avoids a getrandom syscall for every ACK and
// FILE_COMPLETE control frame.
var msgIDPrefix = func() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x", b[:])
}()

var msgIDCounter atomic.Uint64

func newMsgID() string {
	return fmt.Sprintf("%s-%x", msgIDPrefix, msgIDCounter.Add(1))
}
