// The session detail: the phone reads a session's log (read-only) and answers
// its permission questions. The log renders as lines — the agent's words and
// the kinds of its tool work — and the permission card lands on top when the
// daemon asks, because waiting is what the card is for.

import type { LogLine, PermissionOption, PermissionQuestion } from "../sessionView";

interface Props {
  sessionId: string;
  lines: LogLine[];
  more: boolean;
  question: PermissionQuestion | null;
  onBack: () => void;
  onAnswer: (questionId: string, optionId: string) => void;
}

// kindClass maps an update's kind to the quiet styling a phone reads: the
// agent's words are the body, thoughts and tools are quieter.
function kindClass(kind: LogLine["kind"]): string {
  switch (kind) {
    case "user":
      return "log-line log-user";
    case "message":
      return "log-line log-message";
    case "thought":
      return "log-line log-thought";
    case "tool_call":
      return "log-line log-tool";
    default:
      return "log-line log-other";
  }
}

// optionClass colours an option by its flavour: allows are the affirmative
// action, refusals are the caution, and agent-named kinds render as they came.
function optionClass(option: PermissionOption): string {
  switch (option.kind) {
    case "allow_once":
    case "allow_always":
      return "perm-option perm-allow";
    case "reject_once":
    case "reject_always":
      return "perm-option perm-reject";
    default:
      return "perm-option";
  }
}

export function SessionDetail({
  sessionId,
  lines,
  more,
  question,
  onBack,
  onAnswer,
}: Props): React.ReactElement {
  return (
    <div className="session-detail">
      <header className="detail-header">
        <button type="button" className="detail-back" onClick={onBack} aria-label="back">
          ←
        </button>
        <span className="detail-session">{sessionId}</span>
      </header>
      {question !== null ? (
        <div className="perm-card" role="alert">
          <p className="perm-title">{question.title || "The agent needs your answer"}</p>
          <div className="perm-options">
            {question.options.map((option) => (
              <button
                key={option.id}
                type="button"
                className={optionClass(option)}
                onClick={() => onAnswer(question.id, option.id)}
              >
                {option.label}
              </button>
            ))}
          </div>
        </div>
      ) : null}
      <div className="detail-log">
        {more ? <p className="muted log-more">earlier lines exist — the phone reads the tail</p> : null}
        {lines.length === 0 ? (
          <p className="muted log-empty">The log is quiet.</p>
        ) : (
          lines.map((line) => (
            <p key={line.seq} className={kindClass(line.kind)}>
              {line.text !== "" ? line.text : `[${line.kind}]`}
            </p>
          ))
        )}
      </div>
    </div>
  );
}
