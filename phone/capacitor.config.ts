import type { CapacitorConfig } from "@capacitor/cli";

// The phone shell's one Capacitor fact: the app is served from the bundle, so
// the server block stays empty and the native build has nothing to fetch.
const config: CapacitorConfig = {
  appId: "dev.flotilla.phone",
  appName: "Flotilla",
  webDir: "dist",
};

export default config;
