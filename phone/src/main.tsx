import { createRoot } from "react-dom/client";

import { PhoneApp } from "./App";

// The phone's entry point. Capacitor serves this bundle from the device; the
// daemon's phone-role table is what decides what the tunnel may ask.
const root = createRoot(document.getElementById("root")!);
root.render(<PhoneApp pairing={null} relayURL="" status={null} link="idle" entry="fleet" onEntry={() => {}} onPaired={() => {}} onOpenSession={() => {}} onDispatch={() => {}} />);
