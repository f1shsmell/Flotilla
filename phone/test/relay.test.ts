import { describe, expect, it } from "vitest";

import { deriveRoutingToken } from "@hsinsekai-nanami/core";

import { PhoneTunnel } from "../src/relay";

// The routing token is what the relay routes by; the phone derives it from
// the pairing code exactly as the desktop agent does, so both land in the
// same room. The derivation is the kit's own, imported — not reimplemented.
describe("deriveRoutingToken", () => {
  it("is deterministic for one code", async () => {
    expect(await deriveRoutingToken("a-pairing-code")).toBe(
      await deriveRoutingToken("a-pairing-code"),
    );
  });

  it("differs for different codes", async () => {
    expect(await deriveRoutingToken("code-a")).not.toBe(await deriveRoutingToken("code-b"));
  });
});

// The tunnel's message folding: replies land by id, notifications stream to
// the listeners, and a reply for a call nobody waits on is dropped.
describe("PhoneTunnel.onMessage", () => {
  function tunnelWithPending(id: number): PhoneTunnel {
    const tunnel = new PhoneTunnel({ relayURL: "", code: "c" });
    // Reach into the pending map the same way a call would: the tunnel has no
    // connected client, so the folding is what the test holds.
    (tunnel as unknown as { pending: Map<number, unknown> }).pending.set(id, {
      resolve: (value: unknown) => resolved.push({ id, value }),
      reject: (error: Error) => resolved.push({ id, error }),
    });
    return tunnel;
  }

  const resolved: Array<{ id: number; value?: unknown; error?: Error }> = [];

  it("resolves a reply by its id", () => {
    const tunnel = tunnelWithPending(7);
    tunnel.onMessage(JSON.stringify({ jsonrpc: "2.0", id: 7, result: { fleet: 1 } }));
    expect(resolved).toContainEqual({ id: 7, value: { fleet: 1 } });
  });

  it("resolves a refused call with the daemon's own message", () => {
    const tunnel = tunnelWithPending(8);
    tunnel.onMessage(
      JSON.stringify({
        jsonrpc: "2.0",
        id: 8,
        error: { code: -32018, message: "the phone role may not call session.stop" },
      }),
    );
    expect(resolved.some((r) => r.id === 8 && r.error?.message.includes("phone role"))).toBe(true);
  });

  it("drops a reply nobody waits for", () => {
    const tunnel = tunnelWithPending(9);
    tunnel.onMessage(JSON.stringify({ jsonrpc: "2.0", id: 410, result: {} }));
    expect(resolved.every((r) => r.id !== 410)).toBe(true);
  });

  it("streams a notification to the listeners", () => {
    const tunnel = new PhoneTunnel({ relayURL: "", code: "c" });
    const seen: Array<{ method: string; params: unknown }> = [];
    tunnel.onNotification((method, params) => seen.push({ method, params }));
    tunnel.onMessage(
      JSON.stringify({ jsonrpc: "2.0", method: "session.update", params: { id: "a" } }),
    );
    expect(seen).toEqual([{ method: "session.update", params: { id: "a" } }]);
  });

  it("ignores a frame that is not JSON", () => {
    const tunnel = tunnelWithPending(1);
    tunnel.onMessage("this is not json at all");
    expect(resolved.every((r) => r.id !== 1)).toBe(true);
  });
});
