// The phone's three entries plus the pairing gate. A phone with no pairing
// shows the pairing screen; a paired phone shows the fleet, what waits on it,
// and where dispatch happens — nothing else, because the daemon's phone-role
// table refuses everything else and the UI does not offer a button the wire
// would refuse.


import type { PhoneLink } from "./relay";
import {
  parseInbox,
  parsePhoneSessions,
  type PhoneEntry,
  type PhoneSession,
} from "./phoneView";
import { FleetEntry } from "./views/FleetEntry";
import { InboxEntryView } from "./views/InboxEntry";
import { DispatchEntry } from "./views/DispatchEntry";
import { PairingScreen } from "./views/PairingScreen";
import type { PairingPayload } from "./pairing";

interface Props {
  // pairing is the payload the phone read from the desktop's link; null keeps
  // the phone on the pairing screen.
  pairing: PairingPayload | null;
  relayURL: string;
  // status is the raw daemon.status answer the tunnel refreshed; the views
  // project it, never reshape it.
  status: unknown;
  link: PhoneLink;
  entry: PhoneEntry;
  onEntry: (entry: PhoneEntry) => void;
  onPaired: (payload: PairingPayload) => void;
  onOpenSession: (id: string) => void;
  onDispatch: (dir: string) => void;
}

export function PhoneApp(props: Props): React.ReactElement {
  const { pairing, status, link, entry } = props;
  const sessions = parsePhoneSessions((status as { sessions?: unknown })?.sessions);
  const inbox = parseInbox((status as { inbox?: unknown })?.inbox);

  if (pairing === null) {
    return <PairingScreen onPaired={props.onPaired} />;
  }

  return (
    <div className="phone-shell">
      <header className="phone-status" aria-label="link state">
        <span className={`link-dot link-${link}`} aria-hidden="true" />
        <span className="link-word">{link}</span>
        <span className="device-name">{pairing.deviceName}</span>
      </header>
      <main className="phone-main">
        {entry === "fleet" ? (
          <FleetEntry sessions={sessions} onOpen={props.onOpenSession} />
        ) : entry === "inbox" ? (
          <InboxEntryView entries={inbox} onOpen={props.onOpenSession} />
        ) : (
          <DispatchEntry targets={dispatchTargets(sessions)} onDispatch={props.onDispatch} />
        )}
      </main>
      <nav className="phone-bottom" aria-label="entries">
        <BottomButton label="fleet" active={entry === "fleet"} onPress={() => props.onEntry("fleet")} />
        <BottomButton label="inbox" active={entry === "inbox"} onPress={() => props.onEntry("inbox")} />
        <BottomButton label="dispatch" active={entry === "dispatch"} onPress={() => props.onEntry("dispatch")} />
      </nav>
    </div>
  );
}

// dispatchTargets are the workspaces the fleet already serves: the phone
// dispatches into one of them, and registering a project is desktop's
// decision the daemon's own table enforces.
function dispatchTargets(sessions: PhoneSession[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const session of sessions) {
    if (session.dir !== "" && !seen.has(session.dir)) {
      seen.add(session.dir);
      out.push(session.dir);
    }
  }
  return out.sort();
}

function BottomButton({ label, active, onPress }: { label: string; active: boolean; onPress: () => void }): React.ReactElement {
  return (
    <button type="button" className={active ? "phone-tab active" : "phone-tab"} onClick={onPress}>
      {label}
    </button>
  );
}


