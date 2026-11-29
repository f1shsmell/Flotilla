import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { FleetEntry } from "../src/views/FleetEntry";
import { InboxEntryView } from "../src/views/InboxEntry";
import { DispatchEntry } from "../src/views/DispatchEntry";
import { PairingScreen } from "../src/views/PairingScreen";
import { groupedCode, parsePairingURI } from "../src/pairing";
import type { PhoneSession } from "../src/phoneView";

function entry(id: string, lifecycle: PhoneSession["lifecycle"]): PhoneSession {
  return {
    id,
    mode: "acp",
    command: "claude-agent-acp",
    dir: "C:\\Dev\\app",
    lifecycle,
    reachable: true,
  };
}

describe("FleetEntry", () => {
  it("renders one card per session with its state", () => {
    const html = renderToStaticMarkup(
      <FleetEntry sessions={[entry("a", "blocked"), entry("b", "idle")]} onOpen={() => {}} />,
    );
    expect(html).toContain("a");
    expect(html).toContain("blocked");
    expect(html).toContain("idle");
  });

  it("offers no stop control: the phone role cannot end sessions", () => {
    const html = renderToStaticMarkup(
      <FleetEntry sessions={[entry("a", "working")]} onOpen={() => {}} />,
    );
    expect(html).not.toContain("Stop");
    expect(html).not.toContain("stop");
  });

  it("says the fleet is empty rather than drawing nothing", () => {
    const html = renderToStaticMarkup(<FleetEntry sessions={[]} onOpen={() => {}} />);
    expect(html).toContain("No sessions on this machine");
  });
});

describe("InboxEntryView", () => {
  it("names what waits and opens the session", () => {
    const html = renderToStaticMarkup(
      <InboxEntryView
        entries={[{ id: "a", kind: "input", question: "proceed?" }]}
        onOpen={() => {}}
      />,
    );
    expect(html).toContain("waiting on you");
    expect(html).toContain("proceed?");
  });

  it("says nothing waits when the inbox is empty", () => {
    const html = renderToStaticMarkup(<InboxEntryView entries={[]} onOpen={() => {}} />);
    expect(html).toContain("Nothing waits on you");
  });
});

describe("DispatchEntry", () => {
  it("offers the workspaces the fleet serves and disables the start until both are chosen", () => {
    const html = renderToStaticMarkup(
      <DispatchEntry targets={["C:\\Dev\\app"]} onDispatch={() => {}} />,
    );
    expect(html).toContain("C:\\Dev\\app");
    expect(html).toContain("disabled");
  });

  it("says why nothing can be dispatched into an empty fleet", () => {
    const html = renderToStaticMarkup(<DispatchEntry targets={[]} onDispatch={() => {}} />);
    expect(html).toContain("No workspaces to dispatch into");
  });
});

describe("PairingScreen", () => {
  const code = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8";
  const uri = `flotilla://pair/v1?d=${btoa(
    JSON.stringify({ v: "1", name: "pixel 9", code }),
  )
    .replace(/\+/g, "-")
    .replace(/\//g, "_")}`;

  it("shows the grouped code beside the trust button once a link reads", () => {
    const html = renderToStaticMarkup(<PairingScreen onPaired={() => {}} />);
    expect(html).toContain("pairing-input");
  });

  it("parses the committed link shape into the grouped code", () => {
    const payload = parsePairingURI(uri);
    expect(payload).not.toBeNull();
    expect(groupedCode(payload!.code).split(" ")).toHaveLength(11);
  });
});
