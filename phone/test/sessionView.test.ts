import { describe, expect, it } from "vitest";

import {
  parseLogLines,
  parsePermissionQuestion,
  permissionAnswer,
} from "../src/sessionView";

// The phone's session detail reads what the daemon's phone-role gate allows:
// session.history for the log and session.permission for the questions. The
// parsers hold the shapes, and the shapes are what the views render.

describe("parsePermissionQuestion", () => {
  it("reads a question with its options", () => {
    const q = parsePermissionQuestion({
      id: "q1",
      sessionId: "sess-a",
      title: "May I edit the config?",
      options: [
        { id: "allow", name: "Allow" },
        { id: "reject", name: "Reject" },
      ],
    });
    expect(q).not.toBeNull();
    expect(q!.id).toBe("q1");
    expect(q!.options).toHaveLength(2);
    expect(q!.options[0].label).toBe("Allow");
    expect(q!.options[1].label).toBe("Reject");
  });

  it("falls back to the option id when no name is given", () => {
    const q = parsePermissionQuestion({
      id: "q2",
      options: [{ id: "approve" }],
    });
    expect(q!.options[0].label).toBe("approve");
  });

  it("drops a question with no options", () => {
    expect(parsePermissionQuestion({ id: "q3", options: [] })).toBeNull();
  });

  it("drops a question with no id", () => {
    expect(parsePermissionQuestion({ options: [{ id: "allow" }] })).toBeNull();
  });

  it("drops a non-object answer", () => {
    expect(parsePermissionQuestion(null)).toBeNull();
    expect(parsePermissionQuestion("not a question")).toBeNull();
  });

  it("names the session the question belongs to", () => {
    const q = parsePermissionQuestion({
      id: "q4",
      sessionId: "sess-b",
      options: [{ id: "allow", name: "Allow" }],
    });
    expect(q!.sessionId).toBe("sess-b");
  });
});

describe("permissionAnswer", () => {
  it("carries the question's id and the chosen option's id", () => {
    const q = parsePermissionQuestion({
      id: "q1",
      options: [{ id: "allow", name: "Allow" }],
    })!;
    const answer = permissionAnswer(q, "allow");
    expect(answer).toEqual({ questionId: "q1", optionId: "allow" });
  });
});

describe("parseLogLines", () => {
  it("reads the history answer's updates into lines", () => {
    const lines = parseLogLines({
      updates: [
        { seq: 1, kind: "user", text: "fix the login bug" },
        { seq: 2, kind: "thought", text: "looking at the auth module" },
        { seq: 3, kind: "message", text: "fixed it" },
      ],
    });
    expect(lines).toHaveLength(3);
    expect(lines[0].kind).toBe("user");
    expect(lines[2].text).toBe("fixed it");
  });

  it("reads content when text is absent", () => {
    const lines = parseLogLines({ updates: [{ seq: 1, content: "hello" }] });
    expect(lines[0].text).toBe("hello");
  });

  it("names the kind when neither text nor content is present", () => {
    const lines = parseLogLines({ updates: [{ seq: 1, kind: "tool_call" }] });
    expect(lines[0].text).toBe("");
    expect(lines[0].kind).toBe("tool_call");
  });

  it("answers an absent history with no lines", () => {
    expect(parseLogLines(null)).toEqual([]);
    expect(parseLogLines({})).toEqual([]);
  });

  it("keeps the sequence numbers, which is what makes the log a log", () => {
    const lines = parseLogLines({
      updates: [
        { seq: 5, kind: "message", text: "a" },
        { seq: 6, kind: "message", text: "b" },
      ],
    });
    expect(lines.map((l) => l.seq)).toEqual([5, 6]);
  });
});
