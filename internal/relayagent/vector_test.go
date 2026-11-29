package relayagent

import (
	"encoding/base64"
	"encoding/hex"
	"testing"
)

// The vector was computed once by relay-kit's packages/core/src/crypto.ts —
// WebCrypto, the implementation every phone client runs — with these fixed
// scalars and nonces. If Go's schedule answers the same keys, the Go agent
// and any kit-built client complete one handshake.
var webCryptoVector = struct {
	code            string
	initiatorD      string
	responderD      string
	initiatorPubHex string
	responderPubHex string
	initiatorNonce  string
	responderNonce  string
	c2sHex          string
	s2cHex          string
	confirmRHex     string
	confirmIHex     string
}{
	code:            "vec-code",
	initiatorD:      "UK1Oa-07dN7wUiz_Tvq2V0SrfIwEdnotx7wZAg2ZN_U",
	responderD:      "Df9DhEN3UhLXeN3ebQ2rIHyPNFBnVXKgweBxC3kh68Q",
	initiatorPubHex: "04c800061c2c3153014f27b8022d4beca98c0c877d4da3e1e7d2a3057a5cd26f038c78316828878f38cda0ee5ceb7ec6d5d78ed721f1f59029b712938533956193",
	responderPubHex: "040fce09b0ab60d8c4bcc2ccbb28d93b053f706f6eccf93b3903c93610f1d64fd622c1e59a71b9cfca7ab94c0e2302dfa58db815a8f4978b5adfc6aafa321e7ac6",
	initiatorNonce:  "132cb80f144cf98635e637aa6b8ac1eb",
	responderNonce:  "7016023e921f0b8891755eb076332426",
	c2sHex:          "08f46f1dab80e4950d5948f46dd3034a684863e7010be5d04a3bcddb14af32e3",
	s2cHex:          "2c02d50f29cf9d9b220b00cc3f9310b831845f1b1abf5ead5f5cb1fb91c34628",
	confirmRHex:     "a369166a2226918adf1810083cec952ad7f25280796dfc0bc4637b3d50fd21ee",
	confirmIHex:     "2205f1c9c31b311339ca9ebba2ccf751d885198e9adeddbc13be3d88e0586ea7",
}

func mustBase64D(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("decode the scalar: %v", err)
	}
	return raw
}

func mustHex(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(value)
	if err != nil {
		t.Fatalf("decode the hex: %v", err)
	}
	return raw
}

func TestWebCryptoVectorIsTheProtocol(t *testing.T) {
	initiatorPriv, err := privP256(mustBase64D(t, webCryptoVector.initiatorD))
	if err != nil {
		t.Fatalf("the initiator's scalar does not parse: %v", err)
	}
	responderPriv, err := privP256(mustBase64D(t, webCryptoVector.responderD))
	if err != nil {
		t.Fatalf("the responder's scalar does not parse: %v", err)
	}

	initiatorPub := mustHex(t, webCryptoVector.initiatorPubHex)
	responderPub := mustHex(t, webCryptoVector.responderPubHex)
	initiatorNonce := mustHex(t, webCryptoVector.initiatorNonce)
	responderNonce := mustHex(t, webCryptoVector.responderNonce)

	// Each side derives with its own view; both must answer the kit's keys.
	fromInitiator, err := deriveSessionKeys(initiatorPriv, responderPub, webCryptoVector.code,
		initiatorPub, responderPub, initiatorNonce, responderNonce)
	if err != nil {
		t.Fatalf("the initiator's schedule failed: %v", err)
	}
	fromResponder, err := deriveSessionKeys(responderPriv, initiatorPub, webCryptoVector.code,
		initiatorPub, responderPub, initiatorNonce, responderNonce)
	if err != nil {
		t.Fatalf("the responder's schedule failed: %v", err)
	}

	for _, want := range []struct {
		name string
		got  []byte
		hex  string
	}{
		{"c2s", fromInitiator.c2s, webCryptoVector.c2sHex},
		{"s2c", fromInitiator.s2c, webCryptoVector.s2cHex},
		{"confirm-r", fromInitiator.confirmResponder, webCryptoVector.confirmRHex},
		{"confirm-i", fromInitiator.confirmInitiator, webCryptoVector.confirmIHex},
		{"responder c2s", fromResponder.c2s, webCryptoVector.c2sHex},
		{"responder confirm-r", fromResponder.confirmResponder, webCryptoVector.confirmRHex},
	} {
		if got := hex.EncodeToString(want.got); got != want.hex {
			t.Fatalf("%s = %s, want the kit's %s", want.name, got, want.hex)
		}
	}
}
