// The fleet entry: the phone's session list, ordered like the desktop's —
// what needs the user sits highest — with the states the daemon actually
// reported. A card opens the session; nothing else is offered, because the
// phone-role table refuses everything else.

import type { PhoneSession } from "../phoneView";

interface Props {
  sessions: PhoneSession[];
  onOpen: (id: string) => void;
}

// lifecycleClass maps a state to its colour. Unknown and idle are quiet on
// purpose: only the states that need the user draw the eye.
function lifecycleClass(lifecycle: PhoneSession["lifecycle"]): string {
  switch (lifecycle) {
    case "blocked":
      return "badge blocked";
    case "done":
      return "badge done";
    case "working":
      return "badge working";
    case "idle":
      return "badge idle";
    default:
      return "badge unknown";
  }
}

export function FleetEntry({ sessions, onOpen }: Props): React.ReactElement {
  if (sessions.length === 0) {
    return (
      <div className="fleet-empty">
        <p className="fleet-empty-title">No sessions on this machine.</p>
        <p className="muted">Dispatch one from the dispatch tab, or start it on the desktop.</p>
      </div>
    );
  }

  return (
    <ul className="phone-sessions">
      {sessions.map((session) => (
        <li key={session.id} className="session-card-wrap">
          <button
            type="button"
            className="session-row"
            onClick={() => onOpen(session.id)}
          >
            <span className={`card-rail rail-${session.lifecycle}`} aria-hidden="true" />
            <span className="card-main">
              <span className="card-top">
                <span className="session-id">{session.id}</span>
                <span className={lifecycleClass(session.lifecycle)}>
                  <span className="badge-dot" aria-hidden="true" />
                  {session.lifecycle}
                </span>
              </span>
              <span className="card-meta">
                {session.dir !== "" ? <span className="chip chip-dir">{session.dir}</span> : null}
                {session.reachable ? null : <span className="badge down">unreachable</span>}
              </span>
            </span>
          </button>
        </li>
      ))}
    </ul>
  );
}
