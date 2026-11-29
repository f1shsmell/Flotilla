// The session detail's projections: the phone reads a session's log and
// answers its permission questions. Both are projections of what the daemon's
// phone-role gate already allows — session.history and session.permission
// reply — with the rendering shaped for a hand.

export interface PermissionOption {
  id: string;
  label: string;
  // kind is the option's own flavour: allow, reject or something the agent
  // named. The phone renders the flavour, never decides the policy.
  kind?: string;
}

export interface PermissionQuestion {
  id: string;
  sessionId: string;
  title: string;
  options: PermissionOption[];
}

export interface LogLine {
  // seq is the update's own number, which is what makes the log a log.
  seq: number;
  // kind is what the update is: the agent's message, a thought, a tool call.
  kind: string;
  text: string;
}

// parsePermissionQuestion reads one session.permission notification. A
// question without an id or options is dropped: a phone that invented an
// answer's shape would offer buttons that mean nothing.
export function parsePermissionQuestion(raw: unknown): PermissionQuestion | null {
  if (typeof raw !== "object" || raw === null) {
    return null;
  }
  const row = raw as Record<string, unknown>;
  const id = typeof row.id === "string" ? row.id : "";
  if (id === "" || !Array.isArray(row.options) || row.options.length === 0) {
    return null;
  }
  const options: PermissionOption[] = [];
  for (const opt of row.options) {
    const o = (opt ?? {}) as Record<string, unknown>;
    if (typeof o.id !== "string" || o.id === "") {
      continue;
    }
    options.push({
      id: o.id,
      label: typeof o.name === "string" && o.name !== "" ? o.name : o.id,
      kind: typeof o.kind === "string" ? o.kind : undefined,
    });
  }
  if (options.length === 0) {
    return null;
  }
  const sessionId = typeof row.sessionId === "string" ? row.sessionId : "";
  const title = typeof row.title === "string" ? row.title : "";
  return { id, sessionId, title, options };
}

// parseLogLines reads one session.history answer into the lines a phone
// renders. Text updates carry the words; tool calls and thoughts render as
// their kind, because the phone reads the conversation, not the wire's
// plumbing.
export function parseLogLines(raw: unknown): LogLine[] {
  const updates = (raw as { updates?: unknown })?.updates;
  if (!Array.isArray(updates)) {
    return [];
  }
  const out: LogLine[] = [];
  for (const item of updates) {
    const row = (item ?? {}) as Record<string, unknown>;
    const seq = typeof row.seq === "number" ? row.seq : 0;
    const kind = typeof row.kind === "string" && row.kind !== "" ? row.kind : "unknown";
    let text = "";
    if (typeof row.text === "string") {
      text = row.text;
    } else if (typeof row.content === "string") {
      text = row.content;
    }
    out.push({ seq, kind, text });
  }
  return out;
}

// answerPermission is the reply a phone sends. The option's id is the daemon's
// own; the phone names it and the daemon gates it.
export interface PermissionAnswer {
  questionId: string;
  optionId: string;
}

export function permissionAnswer(question: PermissionQuestion, optionId: string): PermissionAnswer {
  return { questionId: question.id, optionId };
}
