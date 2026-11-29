// The phone's one connection: the relay tunnel carries the daemon's own
// JSON-RPC wire, so everything above the tunnel is exactly what a desktop
// window speaks — the daemon's phone-role method table decides what the
// tunnel may ask, and a stranger's refusal is a typed answer, not a silence.
//
// The phone is the E2E initiator: it sends the hello, checks the agent's
// confirm, and only then are its frames sealed. The E2E session comes from
// relay-kit's core package, which the desktop's Go side is pinned to byte for
// byte by the interop vector — the two ends cannot drift apart silently.

import { deriveRoutingToken, E2ESession } from "@hsinsekai-nanami/core";

export { deriveRoutingToken };

export type PhoneLink = "idle" | "connecting" | "live" | "degraded" | "reconnecting" | "stopped";

export interface TunnelOptions {
  relayURL: string;
  code: string;
  // WebSocketImpl lets a test inject a fake socket; Capacitor supplies the
  // platform's own.
  WebSocketImpl?: typeof WebSocket;
}

type PendingCalls = Map<number, { resolve: (value: unknown) => void; reject: (error: Error) => void }>;

// PhoneTunnel is the phone's view of one relay tunnel: it answers whether the
// link is alive, carries requests to the daemon, and streams notifications to
// the handlers the session views register.
export class PhoneTunnel {
  private socket: WebSocket | null = null;
  private session: E2ESession | null = null;
  private nextId = 1;
  private pending: PendingCalls = new Map();
  private listeners: Array<(method: string, params: unknown) => void> = [];
  private linkState: PhoneLink = "idle";
  private stateListeners: Array<(link: PhoneLink) => void> = [];

  constructor(private readonly options: TunnelOptions) {}

  Link(): PhoneLink {
    return this.linkState;
  }

  onLink(fn: (link: PhoneLink) => void): void {
    this.stateListeners.push(fn);
  }

  onNotification(fn: (method: string, params: unknown) => void): void {
    this.listeners.push(fn);
  }

  private setLink(link: PhoneLink): void {
    this.linkState = link;
    for (const fn of this.stateListeners) {
      fn(link);
    }
  }

  // connect opens the relay tunnel and runs the E2E handshake as initiator.
  // A failure is reported through the link state, not thrown: the phone's
  // next screen shows the state the link actually holds.
  async connect(): Promise<void> {
    this.setLink("connecting");
    const routingToken = await deriveRoutingToken(this.options.code);
    const url = `${this.options.relayURL}/c/${routingToken}/__alma_e2e__`;
    const Impl = this.options.WebSocketImpl ?? WebSocket;
    this.socket = new Impl(url);
    (this.socket as InstanceType<typeof WebSocket>).binaryType = "arraybuffer";

    this.socket.onclose = () => {
      if (this.linkState !== "stopped") {
        this.setLink("reconnecting");
      }
    };

    await this.dialTunnel();
    void this.socket.binaryType;
  }

  private dialTunnel(): Promise<void> {
    return new Promise((resolve, reject) => {
      if (!this.socket) {
        reject(new Error("the socket is gone"));
        return;
      }
      const socket = this.socket;
      const openedAt = Date.now();

      socket.onerror = () => {
        this.setLink("reconnecting");
        reject(new Error("the relay tunnel failed"));
      };

      socket.onmessage = (event) => {
        const payload =
          typeof event.data === "string" ? event.data : new Uint8Array(event.data);
        void this.session?.onMessage(payload);
      };

      this.session = new E2ESession({
        role: "initiator",
        code: this.options.code,
        send: (data) => {
          // The socket's send accepts text as given; sealed bytes travel as
          // the buffer source the platform's WebSocket expects.
          socket.send(data as string | Uint8Array<ArrayBuffer>);
        },
        onReady: () => {
          this.setLink("live");
          resolve();
        },
        onFrame: (frame) => {
          // The plaintext is the daemon's wire: one frame in, folded by the
          // id-aware reader the views share. The kit hands objects back.
          this.onMessage(JSON.stringify(frame));
        },
        onError: (message) => {
          this.setLink("reconnecting");
          reject(new Error(message));
          void socket.close();
        },
      });
      void this.session.start();

      // A tunnel that never confirms is a relay that never found the agent:
      // the promise resolves into the connecting state's own timeout.
      setTimeout(() => {
        if (this.linkState === "connecting") {
          reject(new Error("the tunnel never confirmed — is the desktop agent running?"));
        }
      }, 30000);
      void openedAt;
    });
  }

  // call sends one JSON-RPC request and waits for the reply with its id. A
  // dead link rejects the call rather than leaving it pending forever.
  async call(method: string, params?: unknown): Promise<unknown> {
    if (!this.session?.isReady()) {
      throw new Error("the tunnel is not ready");
    }
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      void this.session!.sendFrame({ jsonrpc: "2.0", id, method, params });
    });
  }

  // onMessage folds one tunnel message in: a reply by id, or a notification
  // to every listener.
  onMessage(raw: string): void {
    let message: {
      id?: number;
      result?: unknown;
      error?: { message?: string };
      method?: string;
      params?: unknown;
    };
    try {
      message = JSON.parse(raw);
    } catch {
      return;
    }
    if (message.id !== undefined && this.pending.has(message.id)) {
      const pending = this.pending.get(message.id)!;
      this.pending.delete(message.id);
      if (message.error !== undefined) {
        pending.reject(new Error(message.error.message ?? "the daemon refused the call"));
      } else {
        pending.resolve(message.result);
      }
      return;
    }
    if (message.method !== undefined) {
      for (const fn of this.listeners) {
        fn(message.method, message.params);
      }
    }
  }

  close(): void {
    this.session = null;
    this.socket?.close();
    this.socket = null;
    this.setLink("stopped");
    for (const [, pending] of this.pending) {
      pending.reject(new Error("the tunnel is closed"));
    }
    this.pending.clear();
  }
}
