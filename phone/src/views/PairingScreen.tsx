// The phone's half of pairing (the design's screen two): paste or scan the
// desktop's link, compare the grouped code by eye, and trust. A link this
// build cannot read says so rather than guessing at a code.

import { useState } from "react";

import { groupedCode, parsePairingURI, type PairingPayload } from "../pairing";

interface Props {
  onPaired: (payload: PairingPayload) => void;
}

// failureText names the three refusals the design spells, plus the link-shape
// refusal. No unknown errors: the phone says what went wrong in words.
function failureText(uri: string): string {
  if (uri.trim() === "") {
    return "";
  }
  if (!uri.startsWith("flotilla://pair/v1")) {
    return "that is not a Flotilla pairing link";
  }
  if (parsePairingURI(uri) === null) {
    return "the link is damaged — paste it again from the desktop";
  }
  return "";
}

export function PairingScreen({ onPaired }: Props): React.ReactElement {
  const [uri, setUri] = useState("");
  const payload = parsePairingURI(uri);
  const failure = failureText(uri);

  return (
    <div className="pairing-screen">
      <h1 className="pairing-title">Connect to this machine</h1>
      <p className="pairing-hint">
        Paste the link the desktop's pairing screen shows, or scan its QR.
      </p>
      <textarea
        className="pairing-input"
        aria-label="pairing link"
        placeholder="flotilla://pair/v1?d=…"
        value={uri}
        onChange={(event) => setUri(event.target.value)}
      />
      {failure !== "" ? <p className="pairing-failure">{failure}</p> : null}
      {payload !== null ? (
        <div className="pairing-confirm">
          <p className="pairing-device">
            Pair as <strong>{payload.deviceName || "this device"}</strong>?
          </p>
          {/* The grouped code is what a person compares against the desktop's
              screen: the check that stops a wrong paste or a bad scan. */}
          <p className="pairing-code">{groupedCode(payload.code)}</p>
          <button type="button" className="pairing-trust" onClick={() => onPaired(payload)}>
            Trust and connect
          </button>
        </div>
      ) : null}
    </div>
  );
}
