// TASK-0588 (AC-03): files above the node's limit are refused before anything
// is sent, instead of failing after the whole upload.
import type { UploadSource } from "@/features/files/upload-store";

/** Splits the picked files at `limitBytes`; a file of exactly the limit is accepted. */
export function splitByUploadLimit(
  sources: readonly UploadSource[],
  limitBytes: number | undefined,
): { accepted: UploadSource[]; refused: UploadSource[] } {
  if (limitBytes === undefined) return { accepted: [...sources], refused: [] };
  const accepted: UploadSource[] = [];
  const refused: UploadSource[] = [];
  for (const source of sources) {
    (source.file.size > limitBytes ? refused : accepted).push(source);
  }
  return { accepted, refused };
}
