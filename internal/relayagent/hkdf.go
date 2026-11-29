// Package relayagent is the desktop side of the far lane: the E2E session the
// relay-e2e/v1 protocol spells, the agent that holds a tunnel open to the
// relay, and the bridge that carries the daemon's own frames inside it. The
// relay only ever sees ciphertext; the code — the paired device's whole
// credential — never leaves the two ends.
package relayagent

import (
	"crypto/hmac"
	"crypto/sha256"
)

// hkdfSha256 is RFC 5869 with SHA-256, exactly the subset the protocol uses:
// one extract, one expand, an output width the caller names. Implementing it
// here keeps the tree free of a crypto dependency whose only use is thirty
// well-specified lines.
func hkdfSha256(salt, ikm, info []byte, length int) []byte {
	extractor := hmac.New(sha256.New, salt)
	extractor.Write(ikm)
	prk := extractor.Sum(nil)

	out := make([]byte, 0, length)
	var counter byte = 1
	var previous []byte
	for len(out) < length {
		mac := hmac.New(sha256.New, prk)
		mac.Write(previous)
		mac.Write(info)
		mac.Write([]byte{counter})
		previous = mac.Sum(nil)
		out = append(out, previous...)
		counter++
	}
	return out[:length]
}
