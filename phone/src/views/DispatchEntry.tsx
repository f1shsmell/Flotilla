// The dispatch entry: where a phone starts work — a new session in a
// workspace the fleet already serves. Registering a project is desktop's
// decision, so this entry offers only the directories the daemon answered.

import { useState } from "react";

interface Props {
  targets: string[];
  onDispatch: (dir: string) => void;
}

export function DispatchEntry({ targets, onDispatch }: Props): React.ReactElement {
  const [selected, setSelected] = useState<string | null>(targets[0] ?? null);
  const [agent, setAgent] = useState("");

  if (targets.length === 0) {
    return (
      <div className="dispatch-empty">
        <p className="dispatch-empty-title">No workspaces to dispatch into.</p>
        <p className="muted">A workspace appears here once a session serves it.</p>
      </div>
    );
  }

  return (
    <div className="dispatch-screen">
      <h2 className="dispatch-title">Dispatch a session</h2>
      <ul className="dispatch-targets" aria-label="workspaces">
        {targets.map((dir) => (
          <li key={dir}>
            <button
              type="button"
              className={selected === dir ? "dispatch-target selected" : "dispatch-target"}
              onClick={() => setSelected(dir)}
            >
              {dir}
            </button>
          </li>
        ))}
      </ul>
      <input
        type="text"
        className="dispatch-agent"
        aria-label="agent command"
        placeholder="agent command, e.g. claude-agent-acp"
        value={agent}
        onChange={(event) => setAgent(event.target.value)}
      />
      <button
        type="button"
        className="dispatch-go"
        disabled={selected === null || agent.trim() === ""}
        onClick={() => selected !== null && onDispatch(selected)}
      >
        Start a session here
      </button>
      <p className="muted dispatch-note">Dispatch starts a session in a workspace this machine already serves.</p>
    </div>
  );
}
