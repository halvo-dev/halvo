// Runs the proof of work in a Web Worker (SPEC-0009 D15: without blocking the
// UI). The worker is a same-origin module chunk of the bundle, so the panel's
// CSP (`script-src 'self'`, which also governs workers) allows it. Its URL goes
// through the Trusted Types policy (audit WEB-07): `Worker` below is
// TrustedWorker, under the name Vite needs to find and bundle the worker.
import type { WorkerReply, WorkerRequest } from "@/features/auth/captcha/pow-messages";
import { TrustedWorker } from "@/lib/trusted-types";

const Worker = TrustedWorker;

export interface PowSolveOptions {
  challenge: Uint8Array;
  difficulty: number;
  onProgress: (tried: number) => void;
  signal: AbortSignal;
}

export class PowUnavailable extends Error {
  constructor() {
    super("The proof of work could not run in this browser");
    this.name = "PowUnavailable";
  }
}

/** Resolves the 8-byte nonce; rejects on abort (AbortError) or a worker failure (PowUnavailable). */
export function solvePow({
  challenge,
  difficulty,
  onProgress,
  signal,
}: PowSolveOptions): Promise<Uint8Array> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) {
      reject(signal.reason);
      return;
    }
    let worker: Worker;
    try {
      worker = new Worker(new URL("./pow.worker.ts", import.meta.url), { type: "module" });
    } catch {
      reject(new PowUnavailable());
      return;
    }
    const stop = () => {
      worker.terminate();
      reject(signal.reason);
    };
    signal.addEventListener("abort", stop, { once: true });
    const done = () => {
      signal.removeEventListener("abort", stop);
      worker.terminate();
    };
    worker.onmessage = (event: MessageEvent<WorkerReply>) => {
      const reply = event.data;
      if (reply.type === "progress") {
        onProgress(reply.tried);
      } else if (reply.type === "solved") {
        done();
        resolve(reply.nonce);
      } else {
        done();
        reject(new PowUnavailable());
      }
    };
    worker.onerror = () => {
      done();
      reject(new PowUnavailable());
    };
    const request: WorkerRequest = { challenge, difficulty };
    worker.postMessage(request);
  });
}
