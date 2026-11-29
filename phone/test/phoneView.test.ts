import { describe, expect, it } from "vitest";

import {
  dispatchTargets,
  orderSessions,
  parseInbox,
  parsePhoneSessions,
  type PhoneSession,
} from "../src/phoneView";

function entry(id: string, lifecycle: PhoneSession["lifecycle"], dir = ""): PhoneSession {
  return {
    id,
    mode: "acp",
    command: "claude-agent-acp",
    dir,
    lifecycle,
    reachable: true,
  };
}

// The phone's fleet is the desktop's fleet, ordered by the same promise: what
// needs the user sits highest, and a row the phone cannot classify never
// reads as done.
describe("parsePhoneSessions", () => {
  it("orders what needs the user highest", () => {
    const sessions = parsePhoneSessions({
      sessions: [
        { id: "a", state: "idle" },
        { id: "b", state: "blocked" },
        { id: "c", state: "working" },
      ],
    });
    expect(sessions.map((s) => s.id)).toEqual(["b", "c", "a"]);
  });

  it("reads an unknown state as unknown, never done", () => {
    const sessions = parsePhoneSessions({ sessions: [{ id: "x", state: "mystery" }] });
    expect(sessions[0].lifecycle).toBe("unknown");
  });

  it("drops rows with no id rather than inventing a session", () => {
    const sessions = parsePhoneSessions({ sessions: [{ state: "working" }, { id: "real" }] });
    expect(sessions.map((s) => s.id)).toEqual(["real"]);
  });

  it("answers an absent fleet with an empty list", () => {
    expect(parsePhoneSessions(null)).toEqual([]);
    expect(parsePhoneSessions({})).toEqual([]);
  });
});

describe("orderSessions", () => {
  it("keeps the daemon's order for equal states", () => {
    const ordered = orderSessions([entry("a", "working"), entry("b", "working")]);
    expect(ordered.map((s) => s.id)).toEqual(["a", "b"]);
  });
});

describe("dispatchTargets", () => {
  it("names each served workspace once, sorted", () => {
    const targets = dispatchTargets([
      entry("a", "working", "C:\\Dev\\zeta"),
      entry("b", "working", "C:\\Dev\\alpha"),
      entry("c", "idle", "C:\\Dev\\zeta"),
      entry("d", "working", ""),
    ]);
    expect(targets).toEqual(["C:\\Dev\\alpha", "C:\\Dev\\zeta"]);
  });
});

describe("parseInbox", () => {
  it("keeps the question a session asked", () => {
    const inbox = parseInbox([
      { id: "a", kind: "input", question: "may I edit the config?" },
      { id: "b", kind: "unread" },
      { kind: "input" },
    ]);
    expect(inbox).toHaveLength(2);
    expect(inbox[0].question).toBe("may I edit the config?");
    expect(inbox[1].question).toBe("");
  });
});
