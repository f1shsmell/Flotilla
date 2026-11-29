import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { SessionDetail } from "../src/views/SessionDetail";
import type { LogLine, PermissionQuestion } from "../src/sessionView";

const lines: LogLine[] = [
  { seq: 1, kind: "user", text: "fix the login bug" },
  { seq: 2, kind: "thought", text: "looking at the auth module" },
  { seq: 3, kind: "message", text: "fixed it" },
];

const question: PermissionQuestion = {
  id: "q1",
  sessionId: "sess-a",
  title: "May I edit the config?",
  options: [
    { id: "allow", label: "Allow", kind: "allow_once" },
    { id: "reject", label: "Reject", kind: "reject_once" },
  ],
};

function detail(question: PermissionQuestion | null, logLines = lines, more = false): string {
  return renderToStaticMarkup(
    <SessionDetail
      sessionId="sess-a"
      lines={logLines}
      more={more}
      question={question}
      onBack={() => {}}
      onAnswer={() => {}}
    />,
  );
}

// The session detail is the phone's read-only window plus its answer card.
// The log renders as lines; the permission card lands on top when the daemon
// asks; nothing else is offered, because the phone-role table refuses it.

describe("SessionDetail", () => {
  it("renders the log lines with their kinds", () => {
    const html = detail(null);
    expect(html).toContain("fix the login bug");
    expect(html).toContain("looking at the auth module");
    expect(html).toContain("fixed it");
  });

  it("says the log is quiet when there are no lines", () => {
    const html = detail(null, []);
    expect(html).toContain("The log is quiet");
  });

  it("notes earlier lines exist when the answer was cut", () => {
    const html = detail(null, lines, true);
    expect(html).toContain("earlier lines exist");
  });

  it("renders the permission card with its options", () => {
    const html = detail(question);
    expect(html).toContain("May I edit the config?");
    expect(html).toContain("Allow");
    expect(html).toContain("Reject");
  });

  it("names the session in the header", () => {
    const html = detail(null);
    expect(html).toContain("sess-a");
  });

  it("offers a back control", () => {
    const html = detail(null);
    expect(html).toContain("back");
  });
});
