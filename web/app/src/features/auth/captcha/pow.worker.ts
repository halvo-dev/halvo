// The proof-of-work Web Worker (SPEC-0009 D15, D48): solves one challenge off
// the main thread, so typing, focus and screen readers never wait for it.
// Messages in: { challenge: Uint8Array (38 bytes), difficulty }. Out:
// { type: "progress", tried } every batch, then { type: "solved", nonce, tried }
// or { type: "error" }. The page terminates the worker to cancel.
import { createSolver } from "@/features/auth/captcha/pow";
import type { WorkerReply, WorkerRequest } from "@/features/auth/captcha/pow-messages";

/** Nonces per batch: about 10 to 30 ms on a laptop, so progress stays fluid. */
const BATCH = 1 << 14;

const scope = self as unknown as {
  onmessage: ((event: MessageEvent<WorkerRequest>) => void) | null;
  postMessage: (message: WorkerReply) => void;
};

scope.onmessage = (event) => {
  try {
    const solver = createSolver(event.data.challenge, event.data.difficulty);
    for (;;) {
      const nonce = solver.step(BATCH);
      if (nonce !== undefined) {
        scope.postMessage({ type: "solved", nonce, tried: solver.tried });
        return;
      }
      scope.postMessage({ type: "progress", tried: solver.tried });
    }
  } catch {
    scope.postMessage({ type: "error" });
  }
};
