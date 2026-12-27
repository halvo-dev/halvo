// TASK-0596: the names, helps and errors of the daemon settings.
import { useLingui } from "@lingui/react/macro";
import {
  DAEMON_LIMITS,
  type DaemonField,
  type DaemonNumberField,
  type DaemonProblem,
  type DaemonValues,
  draftOf,
  ORIGINS_MAX,
  PROXIES_MAX,
  SEARCH_SKIP_MAX,
} from "@/features/nodes/node-daemon-model";
import type { Schemas } from "@/lib/api";
import { formatBytes, inputUnits } from "@/lib/format";

export function useDaemonText() {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const mib = inputUnits.mib();

  function range(field: DaemonNumberField): string {
    const { min, max, standard } = DAEMON_LIMITS[field];
    return t`${n(min)} to ${n(max)}, default ${n(standard)}.`;
  }

  function label(field: DaemonField): string {
    switch (field) {
      case "listen":
        return t`Address for console and files`;
      case "sftp_listen":
        return t`Address for SFTP`;
      case "timezone":
        return t`Time zone of the servers`;
      case "cpu_burst":
        return t`Short CPU bursts above the limit`;
      case "installer_memory_mib":
        return t`Memory for installations (${mib})`;
      case "log_max_size_mib":
        return t`Size of a console log file (${mib})`;
      case "log_max_file":
        return t`Console log files per server`;
      case "log_level":
        return t`Log level of the daemon`;
      case "pull_max_bytes":
        return t`Largest download from a URL (${mib})`;
      case "pull_timeout_seconds":
        return t`Time limit of a download from a URL (seconds)`;
      case "search_skip":
        return t`Directories the file search skips`;
      case "disk_check_interval_seconds":
        return t`Disk measurement every (seconds)`;
      case "trusted_proxies":
        return t`Trusted proxies`;
      case "edge":
        return t`Provider in front of the node`;
      case "extra_origins":
        return t`Additional browser addresses`;
    }
  }

  function hint(field: DaemonField): string {
    switch (field) {
      case "listen":
        return t`Port with or without an address of the node, for example :8443 or 203.0.113.5:8443. Open the new port in the firewall first. The panel then uses the new port, and the old one stays open for 10 minutes.`;
      case "sftp_listen":
        return t`Like the address above, with a port of its own. After a change, users have to connect to the new port.`;
      case "timezone":
        return t`For the containers of servers and installations. Empty uses the time zone of the host.`;
      case "cpu_burst":
        return t`A server may use more than its limit for a moment, for example while it starts.`;
      case "installer_memory_mib":
        return t`${range(field)} An installation gets at least this much, also when its server has less.`;
      case "log_max_size_mib":
        return t`${range(field)} The files count towards the disk reserve of the node.`;
      case "log_max_file":
        return t`${range(field)} The oldest file is replaced.`;
      case "log_level":
        return t`Debug writes much more and is meant for troubleshooting.`;
      case "pull_max_bytes": {
        const standard = formatBytes(
          DAEMON_LIMITS[field].standard * 1024 * 1024,
          i18n.locale,
          "binary",
        );
        return t`At most ${n(DAEMON_LIMITS[field].max)}, default ${n(DAEMON_LIMITS[field].standard)} (${standard}). The free disk space of the server limits it too.`;
      }
      case "pull_timeout_seconds":
        return t`${range(field)} A download that takes longer is cancelled.`;
      case "search_skip":
        return t`Up to ${n(SEARCH_SKIP_MAX)} names, one per line. The search never opens a directory with one of these names.`;
      case "disk_check_interval_seconds":
        return t`${range(field)} More often finds a full server sooner, but reads the disk more.`;
      case "trusted_proxies":
        return t`Up to ${n(PROXIES_MAX)} networks of the proxies in front of the node, one per line, for example 203.0.113.0/24. Only they may name the address of a visitor. SFTP always uses the address of the connection.`;
      case "edge":
        return t`With Cloudflare, the node takes the visitor's address from Cloudflare's header, but only from a trusted proxy.`;
      case "extra_origins":
        return t`Up to ${n(ORIGINS_MAX)} addresses besides the panel's whose pages may use console and files, one per line, for example https://games.example.com. They get no sign-in cookies.`;
    }
  }

  function problem(entry: DaemonProblem): string {
    switch (entry.kind) {
      case "listen":
        return t`Enter a port such as :8443, or an IP address with a port such as 203.0.113.5:8443 or [2001:db8::5]:8443.`;
      case "port_shared":
        return t`Console and SFTP need two different ports.`;
      case "number":
        return t`Enter a whole number from ${n(entry.min)} to ${n(entry.max)}.`;
      case "timezone":
        return t`Enter a time zone such as Europe/Berlin.`;
      case "directory":
        return t`${entry.value} is not a directory name. Enter names without a slash.`;
      case "proxy":
        return t`${entry.value} is not a network. Enter an address with a prefix length, for example 203.0.113.7/32.`;
      case "origin":
        return t`${entry.value} cannot be used. Enter an address that starts with https:// and has no path and no wildcard.`;
      case "duplicate":
        return t`${entry.value} is listed twice.`;
      case "too_many":
        return t`Enter at most ${n(entry.max)} entries.`;
    }
  }

  /** What the panel refused without saying more than the field. */
  function refused(field: DaemonField): string {
    switch (field) {
      case "listen":
      case "sftp_listen":
        return problem({ kind: "listen" });
      case "timezone":
        return problem({ kind: "timezone" });
      case "trusted_proxies":
        return t`The panel refused a network. Enter networks with a prefix length, never /0.`;
      case "extra_origins":
        return t`The panel refused an address. Enter https addresses without a path and without a wildcard.`;
      case "search_skip":
        return t`The panel refused a name. Enter directory names without a slash.`;
      case "installer_memory_mib":
      case "log_max_size_mib":
      case "log_max_file":
      case "pull_max_bytes":
      case "pull_timeout_seconds":
      case "disk_check_interval_seconds": {
        const { min, max } = DAEMON_LIMITS[field];
        return problem({ kind: "number", min, max });
      }
      case "cpu_burst":
      case "log_level":
      case "edge":
        return t`The panel refused this value.`;
    }
  }

  /** A configured value in a sentence. */
  function configured(field: DaemonField, values: DaemonValues): string {
    const draft = draftOf(field, values);
    if (draft.mode === "default") return t`Default`;
    if (draft.mode === "none") return field === "sftp_listen" ? t`SFTP off` : t`Skip none`;
    if (field === "cpu_burst") return t`Off`;
    return draft.text.replaceAll("\n", ", ");
  }

  function source(row: Schemas["NodeDaemonSettingRow"]): string {
    switch (row.source) {
      case "default":
        return t`Default`;
      case "env":
        return t`Env file of the node`;
      case "flag":
        return t`Start option of the node`;
      case "remote":
        return t`Panel`;
    }
  }

  return { label, hint, problem, refused, configured, source };
}
