// The inbox entry: what waits on the phone, across the whole fleet — a
// session blocked on a question the phone can answer, or a finished turn it
// has not read. Clicking opens the session where the answer is given.

import type { InboxEntry as InboxRow } from "../phoneView";

interface Props {
  entries: InboxRow[];
  onOpen: (id: string) => void;
}

// kindLabel names the daemon's inbox kinds in the phone's words. An unknown
// kind is shown as it came, never dropped: a hidden waiting session would
// look like nothing was waiting.
function kindLabel(kind: string): string {
  switch (kind) {
    case "input":
      return "waiting on you";
    case "unread":
      return "turn finished";
    default:
      return kind;
  }
}

export function InboxEntryView({ entries, onOpen }: Props): React.ReactElement {
  if (entries.length === 0) {
    return (
      <div className="inbox-empty">
        <p className="inbox-empty-title">Nothing waits on you.</p>
        <p className="muted">A session that stops to ask lands here.</p>
      </div>
    );
  }

  return (
    <ul className="phone-inbox">
      {entries.map((entry) => (
        <li key={entry.id} className="inbox-row">
          <button type="button" className="inbox-card" onClick={() => onOpen(entry.id)}>
            <span className={`inbox-kind kind-${entry.kind}`}>{kindLabel(entry.kind)}</span>
            <span className="inbox-session">{entry.id}</span>
            {entry.question !== "" ? (
              <span className="inbox-question">{entry.question}</span>
            ) : null}
          </button>
        </li>
      ))}
    </ul>
  );
}
