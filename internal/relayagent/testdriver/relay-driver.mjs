// Interop driver: starts the relay-kit fixture relay (copied beside it by the
// test) and a phone client that speaks relay-e2e/v1 with WebCrypto. Prints
// PORT=<n> when ready, then follows the driver script on stdin:
//   CODE <code>     — derive the routing key and register as that code's phone
//   SEAL <json>     — E2E-seal one frame to the agent
//   DONE            — exit 0
// Everything the agent sends back lands on stdout as AGENT <line>.
import http from "node:http";
import crypto from "node:crypto";
import { WebSocketServer, WebSocket } from "ws";
import { startRelayServer } from "./relay-server.mjs";

const subtle = crypto.webcrypto.subtle;
const te = new TextEncoder();
const PROTOCOL = "relay-e2e/v1";

function b64uEncode(bytes) {
  return Buffer.from(bytes).toString("base64url");
}
function b64uDecode(s) {
  return new Uint8Array(Buffer.from(s, "base64url"));
}
function concat(...parts) {
  const total = parts.reduce((n, p) => n + p.length, 0);
  const out = new Uint8Array(total);
  let o = 0;
  for (const p of parts) { out.set(p, o); o += p.length; }
  return out;
}
function timingSafeEqual(a, b) {
  if (a.length !== b.length) return false;
  return crypto.timingSafeEqual(Buffer.from(a), Buffer.from(b));
}
async function hkdfWithLabel(shared, salt, label, transcript) {
  const key = await subtle.importKey("raw", shared, "HKDF", false, ["deriveBits"]);
  const bits = await subtle.deriveBits(
    { name: "HKDF", hash: "SHA-256", salt, info: concat(te.encode(label), transcript) },
    key,
    256,
  );
  return new Uint8Array(bits);
}
async function deriveSessionKeys(p) {
  const peer = await subtle.importKey("raw", p.peerPublicKeyRaw, { name: "ECDH", namedCurve: "P-256" }, false, []);
  const shared = new Uint8Array(await subtle.deriveBits({ name: "ECDH", public: peer }, p.privateKey, 256));
  const transcript = new Uint8Array(
    await subtle.digest("SHA-256", concat(te.encode(PROTOCOL), p.initiatorPublicKeyRaw, p.responderPublicKeyRaw, p.initiatorNonce, p.responderNonce)),
  );
  const salt = te.encode(p.code);
  const importAes = (bits) => subtle.importKey("raw", bits, "AES-GCM", false, ["encrypt", "decrypt"]);
  return {
    c2s: await importAes(await hkdfWithLabel(shared, salt, "c2s|", transcript)),
    s2c: await importAes(await hkdfWithLabel(shared, salt, "s2c|", transcript)),
    confirmResponder: await hkdfWithLabel(shared, salt, "confirm-r|", transcript),
    confirmInitiator: await hkdfWithLabel(shared, salt, "confirm-i|", transcript),
  };
}

// GCM stream: IV = 4 zero bytes + uint64 BE counter, strictly increasing.
class GcmStream {
  constructor(key) {
    this.key = key;
    this.counter = 0n;
    this.lastSeen = null;
  }
  async seal(plain) {
    const iv = new Uint8Array(12);
    new DataView(iv.buffer).setBigUint64(4, this.counter++);
    const ct = new Uint8Array(await subtle.encrypt({ name: "AES-GCM", iv }, this.key, plain));
    return concat(iv, ct);
  }
  async open(frame) {
    const iv = frame.subarray(0, 12);
    const ct = frame.subarray(12);
    const counter = new DataView(iv.buffer, iv.byteOffset + 4, 8).getBigUint64(0);
    if (this.lastSeen !== null && counter <= this.lastSeen) throw new Error("replay");
    this.lastSeen = counter;
    return new Uint8Array(await subtle.decrypt({ name: "AES-GCM", iv }, this.key, ct));
  }
}

async function deriveRoutingToken(code) {
  const key = await subtle.importKey("raw", te.encode(code), "HKDF", false, ["deriveBits"]);
  const bits = await subtle.deriveBits(
    { name: "HKDF", hash: "SHA-256", salt: te.encode(`${PROTOCOL}/routing`), info: new Uint8Array(0) },
    key,
    128,
  );
  return b64uEncode(new Uint8Array(bits));
}

// The relay: the fixture's own server.
const relay = await startRelayServer(0);
const port = relay.port;
console.log(`PORT=${port}`);

// Read driver commands from stdin, one per line.
const rl = (await import("node:readline")).createInterface({ input: process.stdin });
let ws = null;
let keys = null;
let sendStream = null;
let recvStream = null;

for await (const line of rl) {
  const [verb, ...rest] = line.split(" ");
  const argument = rest.join(" ");
  if (verb === "CODE") {
    const code = argument;
    const routingToken = await deriveRoutingToken(code);
    const tokenHash = crypto.createHash("sha256").update(routingToken).digest("hex");
    // The phone path: the E2E session is the initiator, hello first.
    ws = new WebSocket(`ws://127.0.0.1:${port}/c/${routingToken}/__alma_e2e__`);
    await new Promise((resolve, reject) => {
      ws.once("open", resolve);
      ws.once("error", reject);
    });
    const pair = await subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, false, ["deriveBits"]);
    const pub = new Uint8Array(await subtle.exportKey("raw", pair.publicKey));
    const nonce = crypto.getRandomValues(new Uint8Array(16));
    keys = { privateKey: pair.privateKey, pub, nonce, code };
    const hello = JSON.stringify({ t: "hi", epk: b64uEncode(pub), n: b64uEncode(nonce) });
    // The fixture wraps the phone's message as wmsg id t1 toward the agent.
    ws.send(hello);
    // The relay wraps the agent's frames in wmsg; the phone unwraps before
    // reading the handshake, exactly as the desktop's own bridge does.
    const answer = await new Promise((resolve) => {
      ws.once("message", (data) => {
        const wrapper = JSON.parse(data.toString());
        resolve(wrapper.t === "wmsg" ? wrapper.s : JSON.stringify(wrapper));
      });
    });
    const hi = JSON.parse(answer);
    if (hi.t !== "hi") {
      console.log(`AGENT UnexpectedHandshake ${hi.t}`);
      continue;
    }
    const peerPub = b64uDecode(hi.epk);
    const peerNonce = b64uDecode(hi.n);
    keys = await deriveSessionKeys({
      privateKey: pair.privateKey,
      peerPublicKeyRaw: peerPub,
      code,
      initiatorPublicKeyRaw: pub,
      responderPublicKeyRaw: peerPub,
      initiatorNonce: nonce,
      responderNonce: peerNonce,
    });
    const cr = b64uDecode(hi.cr);
    if (!timingSafeEqual(cr, keys.confirmResponder)) {
      console.log("AGENT AuthFailed");
      continue;
    }
    sendStream = new GcmStream(keys.c2s);
    recvStream = new GcmStream(keys.s2c);
    const ok = JSON.stringify({ t: "ok", ci: b64uEncode(keys.confirmInitiator) });
    ws.send(ok);
    console.log("AGENT HandshakeConfirmed");
    // The responder's frames arrive as raw sealed bytes: the relay unwrapped
    // the agent's wmsg on the way through, so the phone reads the ciphertext
    // directly.
    ws.on("message", async (data) => {
      const sealed = typeof data === "string" ? Buffer.from(data) : data;
      const plain = await recvStream.open(new Uint8Array(sealed));
      console.log(`AGENT Frame ${Buffer.from(plain).toString("base64")}`);
    });
  } else if (verb === "SEAL") {
    const raw = Buffer.from(argument, "base64");
    console.error(`DRIVER sealing ${raw.length} bytes, ws state ${ws.readyState}`);
    const sealed = await sendStream.seal(raw);
    console.error(`DRIVER sealed ${sealed.length} bytes, sending`);
    ws.send(sealed);
    console.error("DRIVER sent");
  } else if (verb === "DONE") {
    console.log("AGENT Done");
    relay.close();
    process.exit(0);
  }
}
