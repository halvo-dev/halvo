import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import type { Schemas } from "@/lib/api";

// SPEC-0013 D13, D14, D18 (TASK-0125): the catalog texts of the notification
// and system banner kinds. The panel stores only the kind and its params
// (never text); the client renders the text in its own language. The
// placeholders are the params of each kind (TASK-0123), checked by
// tools/i18ncheck: every line of the two maps is an entry or a comment.

type NotificationKind = Schemas["NotificationKind"];
type SystemBannerKind = Schemas["SystemBannerKind"];

export const notificationMessages: Record<NotificationKind, MessageDescriptor> = {
  backup_failed: msg`A backup of {server_name} failed.`,
  // outcome is "succeeded" or "failed".
  restore_finished: msg`{outcome, select, failed {Restoring a backup of {server_name} failed.} other {A backup of {server_name} was restored.}}`,
  transfer_finished: msg`{server_name} was moved to its new node.`,
  transfer_failed: msg`Moving {server_name} to another node failed.`,
  server_install_failed: msg`Installing {server_name} failed.`,
  update_available: msg`Halvo {version} is available.`,
  node_outdated: msg`The node {node_name} runs the outdated version {version}.`,
  node_offline: msg`The node {node_name} is offline.`,
  recovery_words_missing: msg`No recovery words are set up for encrypted backups. Without them, backups cannot be restored after a panel loss.`,
  // SPEC-0012 D54 (S-14): advisories is the comma-separated list of matched advisory IDs.
  node_runtime_vulnerable: msg`The container runtime on {node_name} has a known vulnerability ({advisories}). Update Docker, runc or the kernel on the node.`,
};

export const systemBannerMessages: Record<SystemBannerKind, MessageDescriptor> = {
  maintenance: msg`Halvo is in maintenance mode while an update runs. Some actions are not available.`,
  update_in_progress: msg`An update is in progress. Some actions may be briefly unavailable.`,
  release_keys_missing: msg`No release signing keys are installed, so updates cannot be verified.`,
  update_index_expired: msg`The update information has expired. Check for updates again.`,
  // node_name for one node; node_count (and no node_name) once the banners are aggregated.
  node_guard_failed: msg`{node_count, plural, =0 {The network guard failed on {node_name}. Its macvlan servers were stopped.} other {The network guard failed on # nodes. Their macvlan servers were stopped.}}`,
  mail_delivery_paused: msg`Mail delivery is paused after repeated failures. Check the mail settings.`,
  // SPEC-0012 D54 (S-14): node_name for one node; node_count (and no node_name) for several. Shown until the host is updated.
  node_runtime_vulnerable: msg`{node_count, plural, =0 {The container runtime on {node_name} has a known vulnerability. Update the node's host packages.} other {The container runtime on # nodes has a known vulnerability. Update the nodes' host packages.}}`,
};

/**
 * The values of a kind's text: every param as given, a missing one as an
 * empty string (a newer or older panel may omit one), and `node_count` as a
 * number for the plural (0 while one node is named).
 */
function values(params: Record<string, string>): Record<string, string | number> {
  const out: Record<string, string | number> = {
    server_name: "",
    node_name: "",
    version: "",
    outcome: "",
    advisories: "",
    ...params,
  };
  const count = Number.parseInt(params.node_count ?? "", 10);
  out.node_count = Number.isFinite(count) && count > 0 ? count : 0;
  return out;
}

/** The text of a notification; the raw kind for one this build does not know. */
export function notificationText(i18n: I18n, kind: string, params: Record<string, string>): string {
  const descriptor = Object.hasOwn(notificationMessages, kind)
    ? notificationMessages[kind as NotificationKind]
    : undefined;
  return descriptor === undefined ? kind : i18n._({ ...descriptor, values: values(params) });
}

/** The text of a system banner; the raw kind for one this build does not know. */
export function systemBannerText(i18n: I18n, kind: string, params: Record<string, string>): string {
  const descriptor = Object.hasOwn(systemBannerMessages, kind)
    ? systemBannerMessages[kind as SystemBannerKind]
    : undefined;
  return descriptor === undefined ? kind : i18n._({ ...descriptor, values: values(params) });
}
