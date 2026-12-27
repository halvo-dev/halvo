// Mounts in the UI (SPEC-0011 D15–D17, D32, D47(5); P-INFRA-07, TASK-0109):
// the draft of the mount editor and the path rules the panel enforces, checked
// here first so the form can point at the problem. Paths are UTF-8: every
// segment at most 255 bytes, the whole path at most 4096 bytes, counted in
// bytes (not characters); no empty, "." or ".." segment, no trailing slash, no
// control character (C0, DEL, C1). The container path lies below /mnt/, or
// outside the denylist of SPEC-0017 D6 where the panel has it (TASK-0597). The
// panel and every daemon validate again (T-P04); this only helps the user.
import { lifecycleSupported } from "@/features/admin-servers/lifecycle-support";
import type { Node, Schemas } from "@/lib/api";

export type Mount = Schemas["Mount"];
export type MountCreate = Schemas["MountCreate"];
export type MountUpdate = Schemas["MountUpdate"];
export type ServerMount = Schemas["ServerMount"];

export const MOUNT_LIMITS = {
  name: 64,
  description: 512,
  segmentBytes: 255,
  pathBytes: 4096,
  serverMounts: 32,
} as const;

export type PathProblem =
  | "required"
  | "not_absolute"
  | "empty_segment"
  | "trailing_slash"
  | "dot_segment"
  | "control"
  | "segment_too_long"
  | "too_long"
  | "not_below_mnt"
  | "reserved";

/** SPEC-0017 D6: refused with everything below them. */
const RESERVED_TREES = ["/proc", "/sys", "/dev", "/tmp"];
/** SPEC-0017 D6: refused as they are; a path below them can be a target. */
const RESERVED_PATHS = [
  "/",
  "/etc",
  "/etc/passwd",
  "/etc/group",
  "/etc/machine-id",
  "/etc/hosts",
  "/etc/hostname",
  "/etc/resolv.conf",
  "/home",
  "/home/container",
];

/** A container path that belongs to the system or to Halvo. */
export function isReservedTarget(path: string): boolean {
  return (
    RESERVED_PATHS.includes(path) ||
    RESERVED_TREES.some((tree) => path === tree || path.startsWith(`${tree}/`))
  );
}

/**
 * The nodes that skip a mount at this container path: below /home/container
 * the node's operator has to allow it, and a node older than NodeLink v1.13
 * takes only paths below /mnt/.
 */
export function nodesSkippingTarget(path: string, nodes: readonly Node[]): Node[] {
  if (path.startsWith("/mnt/")) return [];
  const data = path.startsWith("/home/container/");
  return nodes.filter((node) =>
    data ? node.data_mount_targets_allowed !== true : node.data_mount_targets_allowed == null,
  );
}

const encoder = new TextEncoder();

export function utf8Length(value: string): number {
  return encoder.encode(value).length;
}

/**
 * C0, DEL and (for paths) C1 U+0080–U+009F, like the panel's
 * `unicode.IsControl`; a mount name only excludes C0 and DEL (MountName).
 */
function hasControl(value: string, c1 = true): boolean {
  for (const char of value) {
    const code = char.codePointAt(0) ?? 0;
    if (code <= 0x1f || code === 0x7f || (c1 && code >= 0x80 && code <= 0x9f)) return true;
  }
  return false;
}

/** Byte facts the form shows next to a path input. */
export function pathBytes(path: string): { total: number; longestSegment: number } {
  const segments = path.split("/").slice(1);
  return {
    total: utf8Length(path),
    longestSegment: segments.reduce((max, segment) => Math.max(max, utf8Length(segment)), 0),
  };
}

/** The first rule an absolute host or container path breaks, or undefined. */
export function pathProblem(path: string, kind: "source" | "target"): PathProblem | undefined {
  if (path === "") return "required";
  if (hasControl(path)) return "control";
  if (!path.startsWith("/")) return "not_absolute";
  if (path.length > 1 && path.endsWith("/")) return "trailing_slash";
  const segments = path.split("/").slice(1);
  if (segments.some((segment) => segment === "")) return "empty_segment";
  if (segments.some((segment) => segment === "." || segment === "..")) return "dot_segment";
  if (segments.some((segment) => utf8Length(segment) > MOUNT_LIMITS.segmentBytes)) {
    return "segment_too_long";
  }
  if (utf8Length(path) > MOUNT_LIMITS.pathBytes) return "too_long";
  if (kind !== "target") return undefined;
  if (lifecycleSupported()) return isReservedTarget(path) ? "reserved" : undefined;
  // D32: below /mnt/, never /mnt itself.
  if (segments[0] !== "mnt" || segments.length < 2) return "not_below_mnt";
  return undefined;
}

export interface MountDraft {
  name: string;
  description: string;
  sourcePath: string;
  targetPath: string;
  readOnly: boolean;
  userMountable: boolean;
  nodeIds: string[];
  eggIds: string[];
}

export function mountDraft(mount?: Mount): MountDraft {
  return {
    name: mount?.name ?? "",
    description: mount?.description ?? "",
    sourcePath: mount?.source_path ?? "",
    targetPath: mount?.target_path ?? "/mnt/",
    // MountCreate: read_only defaults to true, user_mountable to false.
    readOnly: mount?.read_only ?? true,
    userMountable: mount?.user_mountable ?? false,
    nodeIds: mount?.node_ids ?? [],
    eggIds: mount?.egg_ids ?? [],
  };
}

export type DraftField = "name" | "description" | "source_path" | "target_path";

export type DraftProblem =
  | { field: "name"; kind: "required" | "too_long" | "control" }
  | { field: "description"; kind: "too_long" | "control" }
  | { field: "source_path" | "target_path"; kind: PathProblem };

export function checkMountDraft(draft: MountDraft): DraftProblem[] {
  const problems: DraftProblem[] = [];
  const name = draft.name.trim();
  if (name === "") problems.push({ field: "name", kind: "required" });
  else if ([...name].length > MOUNT_LIMITS.name) problems.push({ field: "name", kind: "too_long" });
  else if (hasControl(name, false)) problems.push({ field: "name", kind: "control" });
  if ([...draft.description].length > MOUNT_LIMITS.description) {
    problems.push({ field: "description", kind: "too_long" });
  } else if (draft.description.includes("\u0000")) {
    problems.push({ field: "description", kind: "control" });
  }
  const source = pathProblem(draft.sourcePath, "source");
  if (source !== undefined) problems.push({ field: "source_path", kind: source });
  const target = pathProblem(draft.targetPath, "target");
  if (target !== undefined) problems.push({ field: "target_path", kind: target });
  return problems;
}

function sameSet(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value) => b.includes(value));
}

export function mountCreate(draft: MountDraft): MountCreate {
  return {
    name: draft.name.trim(),
    description: draft.description,
    source_path: draft.sourcePath,
    target_path: draft.targetPath,
    read_only: draft.readOnly,
    user_mountable: draft.userMountable,
    node_ids: draft.nodeIds,
    egg_ids: draft.eggIds,
  };
}

/** Only the changed fields (MountUpdate needs at least one); undefined when nothing changed. */
export function mountUpdate(mount: Mount, draft: MountDraft): MountUpdate | undefined {
  const update: MountUpdate = {};
  const name = draft.name.trim();
  if (name !== mount.name) update.name = name;
  if (draft.description !== mount.description) update.description = draft.description;
  if (draft.sourcePath !== mount.source_path) update.source_path = draft.sourcePath;
  if (draft.targetPath !== mount.target_path) update.target_path = draft.targetPath;
  if (draft.readOnly !== mount.read_only) update.read_only = draft.readOnly;
  if (draft.userMountable !== mount.user_mountable) update.user_mountable = draft.userMountable;
  if (!sameSet(draft.nodeIds, mount.node_ids)) update.node_ids = draft.nodeIds;
  if (!sameSet(draft.eggIds, mount.egg_ids)) update.egg_ids = draft.eggIds;
  return Object.keys(update).length > 0 ? update : undefined;
}

/**
 * Narrowing the nodes or eggs, or clearing user_mountable, removes the mount
 * from servers it no longer fits (updateMount); the editor warns before.
 */
export function narrowsAssignments(mount: Mount, draft: MountDraft): boolean {
  const narrowed = (before: readonly string[], after: readonly string[]) =>
    after.length > 0 && (before.length === 0 || before.some((id) => !after.includes(id)));
  return (
    narrowed(mount.node_ids, draft.nodeIds) ||
    narrowed(mount.egg_ids, draft.eggIds) ||
    (mount.user_mountable && !draft.userMountable)
  );
}
