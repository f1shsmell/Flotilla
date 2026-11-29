import net from "node:net";

import {
  CAPABILITIES,
  FrameDecoder,
  MIN_PROTOCOL_VERSION,
  ProtocolError,
  PROTOCOL_VERSION,
  RpcError,
  encodeControl,
  encodeData,
  type Handshake,
  type RpcMessage,
} from "./wire";

export interface ClientHandlers {
  onNotification?: (method: string, params: unknown) => void;
  onData?: (stream: number, payload: Buffer) => void;
  onClose?: (error?: Error) => void;
}

export interface ConnectOptions {
  // path is the pipe path for a local daemon. A remote daemon is reached
  // through a forward's loopback port instead, and names host and port.
  path?: string;
  tcp?: { host: string; port: number };
  token: string;
  role: string;
  client?: string;
  session?: string;
  handlers?: ClientHandlers;
  timeoutMs?: number;
}

interface Pending {
  method: string;
  resolve: (value: unknown) => void;
  reject: (error: Error) => void;
}

// DaemonClient is one authenticated connection to the daemon. It owns the
// framing and the request bookkeeping; callers only name methods.
// A named pipe has no pending instance between one accept and the next, so a
// dial can land in that gap and be told the endpoint does not exist. These are
// the codes worth retrying; anything else is a real failure.
const retryable = new Set(["ENOENT", "EBUSY", "EPIPE"]);

const dialRetryIntervalMs = 10;

async function dialWithRetry(path: string, deadline: number): Promise<net.Socket> {
  for (;;) {
    try {
      return await new Promise<net.Socket>((resolve, reject) => {
        const socket = net.connect(path);
        socket.once("connect", () => {
          socket.removeListener("error", reject);
          resolve(socket);
        });
        socket.once("error", reject);
      });
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code ?? "";
      if (!retryable.has(code) || Date.now() > deadline) {
        throw error;
      }
      await new Promise((resolve) => setTimeout(resolve, dialRetryIntervalMs));
    }
  }
}

// connectTcp opens one authenticated client through an SSH forward's local
// loopback port. The wire is byte-for-byte the pipe's: the handshake, the
// token gate and the frames do not know the transport changed.
async function connectTcp(options: ConnectOptions, timeoutMs: number): Promise<DaemonClient> {
  const remote = options.tcp;
  if (remote === undefined) {
    throw new Error("connectTcp: no forward port named");
  }
  const socket = await new Promise<net.Socket>((resolve, reject) => {
    const attempt = net.connect({ host: remote.host, port: remote.port });
    const timer = setTimeout(() => {
      attempt.destroy();
      reject(new Error(`forward ${remote.host}:${remote.port} timed out`));
    }, timeoutMs);
    attempt.once("connect", () => {
      clearTimeout(timer);
      resolve(attempt);
    });
    attempt.once("error", (error: Error) => {
      clearTimeout(timer);
      reject(error);
    });
  });
  return DaemonClient.adopt(socket, options, timeoutMs, `${remote.host}:${remote.port}`);
}

export class DaemonClient {
  private readonly decoder = new FrameDecoder();
  private readonly pending = new Map<number, Pending>();
  private nextId = 1;
  private closed = false;
  private onHandshake?: (hello: Handshake) => void;

  private constructor(
    private readonly socket: net.Socket,
    private readonly handlers: ClientHandlers,
  ) {}

  static connect(options: ConnectOptions): Promise<DaemonClient> {
    const timeoutMs = options.timeoutMs ?? 5000;

    if (options.tcp !== undefined) {
      return connectTcp(options, timeoutMs);
    }
    if (options.path === undefined) {
      return Promise.reject(new Error("connect names neither a pipe path nor a forward port"));
    }

    const path = options.path;
    if (path === undefined) {
      return Promise.reject(new Error("connect names neither a pipe path nor a forward port"));
    }
    return dialWithRetry(path, Date.now() + timeoutMs).then((socket) =>
      DaemonClient.adopt(socket, options, timeoutMs, path),
    );
  }

  // adopt runs the handshake on an already-connected socket, which is where
  // both transports meet: the pipe dial and the forward port land here with
  // the same bytes to exchange.
  static adopt(
    socket: net.Socket,
    options: ConnectOptions,
    timeoutMs: number,
    name: string,
  ): Promise<DaemonClient> {
    return new Promise((resolve, reject) => {
      const client = new DaemonClient(socket, options.handlers ?? {});
      let settled = false;

      const timer = setTimeout(() => {
        socket.destroy();
        if (!settled) {
          settled = true;
          reject(new Error(`handshake with ${name} timed out`));
        }
      }, timeoutMs);

      client.onHandshake = (hello) => {
        clearTimeout(timer);
        if (settled) {
          return;
        }
        settled = true;
        if (hello.error) {
          socket.destroy();
          reject(new Error(`${name} rejected the connection: ${hello.error}`));
          return;
        }
        if (hello.version < MIN_PROTOCOL_VERSION) {
          // Only a dialect older than this build serves is refused. A newer
          // daemon is a newer window elsewhere: its extra fields are simply
          // not read here, and the capability set decides what travels.
          socket.destroy();
          reject(
            new Error(
              `peer speaks protocol ${hello.version}, this build serves ${MIN_PROTOCOL_VERSION} and later`,
            ),
          );
          return;
        }
        resolve(client);
      };

      // The socket is already connected: the dial resolved on "connect", so the
      // handshake goes out now rather than on an event that has passed.
      socket.write(
        encodeControl({
          version: PROTOCOL_VERSION,
          capabilities: CAPABILITIES,
          token: options.token,
          role: options.role,
          client: options.client,
          session: options.session,
        }),
      );

      socket.on("data", (chunk: Buffer) => client.onChunk(chunk));

      socket.on("error", (error: Error) => {
        if (!settled) {
          settled = true;
          clearTimeout(timer);
          reject(error);
        }
        client.fail(error);
      });

      socket.on("close", () => {
        if (!settled) {
          settled = true;
          clearTimeout(timer);
          reject(new Error(`${name} closed before the handshake`));
        }
        client.fail(new Error("connection closed"));
      });
    });
  }

  get alive(): boolean {
    return !this.closed;
  }

  call<T>(method: string, params?: unknown, timeoutMs = 15000): Promise<T> {
    if (this.closed) {
      return Promise.reject(new Error(`${method}: the connection is closed`));
    }

    const id = this.nextId++;
    return new Promise<T>((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new RpcError(method, -1, "timed out"));
      }, timeoutMs);

      this.pending.set(id, {
        method,
        resolve: (value) => {
          clearTimeout(timer);
          resolve(value as T);
        },
        reject: (error) => {
          clearTimeout(timer);
          reject(error);
        },
      });

      this.socket.write(encodeControl({ jsonrpc: "2.0", id, method, params }));
    });
  }

  notify(method: string, params?: unknown): void {
    if (this.closed) {
      return;
    }
    this.socket.write(encodeControl({ jsonrpc: "2.0", method, params }));
  }

  sendData(stream: number, payload: Buffer): void {
    if (this.closed) {
      return;
    }
    this.socket.write(encodeData(stream, payload));
  }

  close(): void {
    if (this.closed) {
      return;
    }
    this.closed = true;
    this.socket.destroy();
  }

  private onChunk(chunk: Buffer): void {
    let frames;
    try {
      frames = this.decoder.push(chunk);
    } catch (error) {
      this.fail(error instanceof Error ? error : new Error(String(error)));
      return;
    }

    for (const frame of frames) {
      if (frame.kind === "data") {
        this.handlers.onData?.(frame.stream, frame.payload);
        continue;
      }
      this.onControl(frame.payload);
    }
  }

  private onControl(payload: Buffer): void {
    let message: RpcMessage & Handshake;
    try {
      message = JSON.parse(payload.toString("utf8"));
    } catch {
      this.fail(new ProtocolError("control frame is not JSON"));
      return;
    }

    if (message.method !== undefined) {
      this.handlers.onNotification?.(message.method, message.params);
      return;
    }

    if (message.id !== undefined) {
      const waiting = this.pending.get(message.id);
      if (!waiting) {
        return;
      }
      this.pending.delete(message.id);
      if (message.error) {
        waiting.reject(new RpcError(waiting.method, message.error.code, message.error.message));
      } else {
        waiting.resolve(message.result);
      }
      return;
    }

    this.onHandshake?.(message);
  }

  private fail(error: Error): void {
    if (this.closed) {
      return;
    }
    this.closed = true;

    for (const [, waiting] of this.pending) {
      waiting.reject(error);
    }
    this.pending.clear();
    this.handlers.onClose?.(error);
  }
}
