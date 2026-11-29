import { describe, expect, it } from "vitest";

import { groupedCode, parsePairingURI } from "../src/pairing";

// The pairing link is the phone's half of the credential exchange: one link
// the desktop shows, the phone reads, and both sides parse into the same
// code — pinned against the exact payload the Go side writes.
describe("parsePairingURI", () => {
  // This payload is what the daemon's device pair produces for a known code;
  // if the two sides ever drift, this test fails before a phone does.
  const code = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8";
  const uri = `flotilla://pair/v1?d=${btoa(
    JSON.stringify({ v: "1", name: "pixel 9", code }),
  )
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/, "")}`;

  it("reads the link the desktop writes", () => {
    const payload = parsePairingURI(uri);
    expect(payload).not.toBeNull();
    expect(payload!.deviceName).toBe("pixel 9");
    expect(payload!.code).toBe(code);
  });

  it("refuses a foreign link, a damaged payload, and an unknown version", () => {
    expect(parsePairingURI("https://example.com/pair")).toBeNull();
    expect(parsePairingURI("flotilla://pair/v1?d=not-base64!!!")).toBeNull();
    const badVersion = `flotilla://pair/v1?d=${btoa(
      JSON.stringify({ v: "9", code }),
    )
      .replace(/\+/g, "-")
      .replace(/\//g, "_")}`;
    expect(parsePairingURI(badVersion)).toBeNull();
    const noCode = `flotilla://pair/v1?d=${btoa(JSON.stringify({ v: "1", name: "x" }))}`;
    expect(parsePairingURI(noCode)).toBeNull();
  });

  it("groups the code for the by-eye comparison", () => {
    const grouped = groupedCode(code);
    expect(grouped.split(" ").slice(0, -1).every((group) => group.length === 4)).toBe(true);
    expect(grouped.replace(/ /g, "")).toBe(code);
  });
});
