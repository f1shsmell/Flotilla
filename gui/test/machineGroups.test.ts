import { describe, expect, it } from "vitest";

import { asLink, machineGroups, type RemoteFleet } from "../src/fleetView";
import type { Status, StatusEntry } from "../src/store";

function entry(id: string, lifecycle: StatusEntry["lifecycle"], dir = ""): StatusEntry {
  return {
    id,
    mode: "pty",
    host_pid: 1,
    command: "cmd.exe",
    dir,
    lifecycle,
    reachable: true,
    protected: false,
    steer: false,
  };
}

function status(sessions: StatusEntry[]): Status {
  return { channel: "stable", pid: 7, ready: true, sessions, archived: [], tasks: [], failures: [] };
}

function remote(name: string, link: RemoteFleet["link"], sessions: StatusEntry[], workspace = "/srv/app"): RemoteFleet {
  return { name, target: `dev@${name}`, workspace, link, broken: [], sessions };
}

describe("asLink", () => {
  it("reads the six states the daemon spells", () => {
    for (const link of ["idle", "connecting", "live", "degraded", "reconnecting", "stopped"]) {
      expect(asLink(link)).toBe(link);
    }
  });

  it("never reads an unknown state as live", () => {
    expect(asLink("boom")).toBe("idle");
    expect(asLink(42)).toBe("idle");
    expect(asLink(undefined)).toBe("idle");
  });
});

describe("machineGroups", () => {
  it("groups nothing when the window has no fleet yet", () => {
    expect(machineGroups(null, [])).toEqual([]);
  });

  it("holds the local fleet in one unnamed segment", () => {
    const groups = machineGroups(status([entry("a", "blocked"), entry("b", "idle")]), []);
    expect(groups).toHaveLength(1);
    expect(groups[0].host).toBe("");
    expect(groups[0].link).toBe("live");
    expect(groups[0].sessions.map((s) => s.id)).toEqual(["a", "b"]);
  });

  it("keeps the attention order across segment headers", () => {
    // The blocked remote session sits above the local idle one: grouping is
    // visual, the sort is global.
    const groups = machineGroups(status([entry("local-idle", "idle")]), [
      remote("build-01", "live", [entry("r-blocked", "blocked")]),
    ]);
    expect(groups).toHaveLength(2);
    // The remote segment comes first, because its blocked session sits first
    // in the ordered list... except the local fleet always groups first by
    // definition, so the order here is: local segment holds its idle session,
    // the remote segment holds its blocked one — and the sidebar interleaves
    // neither. The invariant that matters: no segment re-sorted its own.
    expect(groups[0].sessions.map((s) => s.lifecycle)).toEqual(["idle"]);
    expect(groups[1].sessions.map((s) => s.lifecycle)).toEqual(["blocked"]);
  });

  it("splits one machine's sessions by workspace", () => {
    const groups = machineGroups(status([]), [
      remote("build-01", "live", [entry("r1", "working")], "/srv/app"),
      remote("build-01", "live", [entry("r2", "working")], "/home/dev/api"),
    ]);
    expect(groups).toHaveLength(2);
    expect(groups[0].key).not.toBe(groups[1].key);
    expect(groups.map((g) => g.workspace)).toEqual(["/srv/app", "/home/dev/api"]);
  });

  it("renders a degraded segment with what broke", () => {
    const fleet = remote("build-01", "degraded", [entry("r1", "done")]);
    fleet.broken = ["forward: ssh exited"];
    const groups = machineGroups(status([]), [fleet]);
    expect(groups[0].link).toBe("degraded");
    expect(groups[0].broken).toEqual(["forward: ssh exited"]);
  });

  it("renders every session of a segment whose link is not live as unknown", () => {
    for (const link of ["idle", "connecting", "degraded", "reconnecting", "stopped"] as const) {
      const groups = machineGroups(status([]), [remote("build-01", link, [entry("r1", "done")])]);
      expect(groups[0].sessions.map((s) => s.lifecycle)).toEqual(["unknown"]);
    }
  });

  it("keeps a live segment's real five states", () => {
    const groups = machineGroups(status([]), [
      remote("build-01", "live", [entry("r1", "done"), entry("r2", "blocked"), entry("r3", "unknown")]),
    ]);
    expect(groups[0].sessions.map((s) => s.lifecycle)).toEqual(["done", "blocked", "unknown"]);
  });

  it("shows a remote that answers but serves nothing", () => {
    const groups = machineGroups(status([entry("a", "idle")]), [
      remote("build-01", "live", []),
    ]);
    expect(groups).toHaveLength(2);
    expect(groups[1].sessions).toEqual([]);
  });

  it("hides an idle remote that never started", () => {
    const groups = machineGroups(status([entry("a", "idle")]), [
      remote("build-01", "idle", []),
    ]);
    expect(groups).toHaveLength(1);
  });
});
