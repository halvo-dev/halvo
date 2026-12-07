// The messages between the page and the proof-of-work worker (pow.worker.ts).
export interface WorkerRequest {
  challenge: Uint8Array;
  difficulty: number;
}

export type WorkerReply =
  | { type: "progress"; tried: number }
  | { type: "solved"; nonce: Uint8Array; tried: number }
  | { type: "error" };
