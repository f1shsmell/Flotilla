// The far tier as the window holds it: one control connection per remote
// daemon, dialed through the forward's loopback port with that daemon's own
// token. The wire is the pipe's, so every method a local daemon answers, a far
// one answers too; what differs is who holds the link, and this file is where
// the window holds it.

import fs from "node:fs/promises";
import path from "node:path";

import { DaemonClient } from "./client";
import { methods } from "./contract";

// RemoteStatus is one remote as the local daemon's remote.list answers it.
export interface RemoteStatus {
  name: string;
  target: string;
  workspace: string;
  port: number;
  // addr is the loopback hostport of the forward's local end, empty while the
  // remote is idle.
  addr: string;
  // state is the link, in the six words the supervisor spells.
  state: string;
  since: string;
}

// RemoteLink is the six-state health of one remote's connection, as the local
// daemon's supervisor spells it. A state this build cannot name is idle, never
// live: an unknown state must not claim the machine answers.
export type RemoteLink = RemoteStatus["state"];

// RemoteSession is one far session as its own daemon reports it. It is the
// same shape the local fleet's entries carry, because both daemons speak one
// wire; a field the renderer cannot name is dropped by the parser, not guessed.
export interface RemoteSession {
  id: string;
  mode: string;
  command: string;
  dir: string;
  state: string;
  reachable: boolean;
}

export interface RemoteFleetSnapshot {
  remotes: RemoteStatus[];
  // fleets hold the sessions each live remote's own daemon reported, keyed by
  // the remote's name. A remote that does not answer has no entry: absence is
  // the honest answer, not an empty fleet.
  fleets: Record<string, RemoteSession[]>;
}

// RemotePool is the window's set of far connections. The local daemon owns the
// forwards and the supervisors; this pool only rides them, and one connection
// per remote is what keeps each far daemon's answers apart.
export class RemotePool {
  private readonly channel: string;
  private readonly clientId: string;
  private readonly remoteRoot: string;
  private readonly clients = new Map<string, DaemonClient>();

  constructor(options: { channel: string; clientId: string; remoteRoot: string }) {
    this.channel = options.channel;
    this.clientId = options.clientId;
    this.remoteRoot = options.remoteRoot;
  }

  // list asks the local daemon for the address book and the link states.
  async list(local: DaemonClient): Promise<RemoteStatus[]> {
    const answer = await local.call<{ remotes?: unknown }>(methods.daemon.MethodRemoteList);
    const remotes = Array.isArray(answer?.remotes) ? answer.remotes : (answer as unknown);
    if (!Array.isArray(remotes)) {
      return [];
    }
    return remotes.map(parseRemoteStatus).filter((r): r is RemoteStatus => r !== null);
  }

  // fleet fetches one live remote's own fleet. The token is the far daemon's,
  // from the file under the remote root, which is the same file the forward's
  // supervisor reads.
  async fleet(remote: RemoteStatus): Promise<RemoteSession[] | null> {
    if (!remote.addr) {
      return null;
    }
    let client = this.clients.get(remote.name);
    if (client === undefined || !client.alive) {
      let token = "";
      try {
        token = (await fs.readFile(path.join(this.remoteRoot, `${remote.name}.token`), "utf8")).trim();
      } catch {
        return null;
      }
      if (token === "") {
        return null;
      }
      const [host, port] = splitHostPort(remote.addr);
      if (host === "" || port === 0) {
        return null;
      }
      client = await DaemonClient.connect({
        tcp: { host, port },
        token,
        role: "gui",
        client: this.clientId,
        timeoutMs: 5000,
      });
      this.clients.set(remote.name, client);
    }
    try {
      const answer = await client.call<{ sessions?: unknown }>(methods.daemon.MethodStatus);
      const sessions = (answer as { sessions?: unknown })?.sessions;
      if (!Array.isArray(sessions)) {
        return [];
      }
      return sessions.map(parseRemoteSession).filter((s): s is RemoteSession => s !== null);
    } catch (error) {
      client.close();
      this.clients.delete(remote.name);
      throw error;
    }
  }

  close(): void {
    for (const client of this.clients.values()) {
      client.close();
    }
    this.clients.clear();
  }
}

function parseRemoteSession(raw: unknown): RemoteSession | null {
  if (typeof raw !== "object" || raw === null) {
    return null;
  }
  const row = raw as Record<string, unknown>;
  if (typeof row.id !== "string" || row.id === "") {
    return null;
  }
  return {
    id: row.id,
    mode: typeof row.mode === "string" ? row.mode : "",
    command: typeof row.command === "string" ? row.command : "",
    dir: typeof row.dir === "string" ? row.dir : "",
    state: typeof row.state === "string" ? row.state : "unknown",
    reachable: row.reachable === true,
  };
}

function parseRemoteStatus(raw: unknown): RemoteStatus | null {
  if (typeof raw !== "object" || raw === null) {
    return null;
  }
  const row = raw as Record<string, unknown>;
  if (typeof row.name !== "string" || row.name === "") {
    return null;
  }
  return {
    name: row.name,
    target: typeof row.target === "string" ? row.target : "",
    workspace: typeof row.workspace === "string" ? row.workspace : "",
    port: typeof row.port === "number" ? row.port : 0,
    addr: typeof row.addr === "string" ? row.addr : "",
    state: asRemoteLink(row.state),
    since: typeof row.since === "string" ? row.since : "",
  };
}

function asRemoteLink(value: unknown): RemoteLink {
  const links: readonly string[] = ["idle", "connecting", "live", "degraded", "reconnecting", "stopped"];
  return typeof value === "string" && links.includes(value)
    ? (value as RemoteLink)
    : "idle";
}

// splitHostPort reads a loopback hostport the forward reported. IPv6 literals
// keep their brackets; only loopback ever arrives, so the simple split holds.
function splitHostPort(hostport: string): [string, number] {
  const cut = hostport.lastIndexOf(":");
  if (cut < 0) {
    return ["", 0];
  }
  const port = Number.parseInt(hostport.slice(cut + 1), 10);
  if (!Number.isFinite(port)) {
    return ["", 0];
  }
  return [hostport.slice(0, cut) || "127.0.0.1", port];
}
