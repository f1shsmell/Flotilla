# Relay fixture driver

`relay-server.mjs` is relay-kit's own Node fixture relay (MIT, from
github.com/f1shsmell/relay-kit, LICENSE beside it), copied here so the
interop test can run it without touching the read-only refs/ checkout. The
test installs `ws` into a temp copy of this directory at run time and spawns
`relay-driver.mjs`, which drives the phone side of the protocol with
WebCrypto — the same crypto family every kit-built client runs.

The committed test skips unless `ws` can be installed: the fixture run
verifies framing (wopen/wmsg/wclose wrapping and the E2E handshake through
the relay's own splice), while the cryptography is already pinned
byte-for-byte by the WebCrypto vector test.
