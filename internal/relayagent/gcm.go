package relayagent

import (
	"crypto/aes"
	"crypto/cipher"
	"fmt"
)

// gcmCipher hides the cipher construction from the stream, so the stream is
// only about counters and the cipher only about the AEAD.
type gcmCipher struct {
	aead cipher.AEAD
	key  []byte
}

func newGCM(key []byte) gcmCipher {
	block, err := aes.NewCipher(key)
	if err != nil {
		// A 32-byte key always builds; a failure here is a caller bug, and
		// panicking is the honest answer for one.
		panic(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcmCipher{aead: aead, key: key}
}

func (g gcmCipher) seal(iv, plain []byte) ([]byte, error) {
	return g.aead.Seal(nil, iv, plain, nil), nil
}

func (g gcmCipher) open(iv, sealed []byte) ([]byte, error) {
	plain, err := g.aead.Open(nil, iv, sealed, nil)
	if err != nil {
		// The caller turns a failed open into the session's death; the
		// cipher's own sentence carries the reason.
		return nil, fmt.Errorf("open a sealed frame: %w", err)
	}
	return plain, nil
}
