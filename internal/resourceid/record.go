// Package resourceid derives stable broker record IDs from native identities.
package resourceid

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Hash separates native identity components before hashing them.
func Hash(kind string, parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		hash.Write([]byte(strconv.Itoa(len(part))))
		hash.Write([]byte{':'})
		hash.Write([]byte(part))
	}
	return kind + ":" + hex.EncodeToString(hash.Sum(nil))
}

// Process returns the existing process stream ID for a qualified native reference.
func Process(ref *v1.ProcessRef) string {
	pid := strconv.FormatUint(uint64(ref.GetPid()), 10)
	start := strconv.FormatUint(ref.GetStartToken(), 10)
	if strings.HasPrefix(ref.GetNamespace(), "pid:[") {
		return ref.GetHostId() + "/" + ref.GetBootId() + "/" + ref.GetNamespace() + "/" + pid + "/" + start
	}
	return Hash("process", ref.GetHostId(), ref.GetBootId(), ref.GetNamespace(), pid, start)
}
