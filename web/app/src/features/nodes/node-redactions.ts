// TASK-0596: the names of what a diagnostics bundle blacks out. The node sends
// keys, some of them names of its settings; a key nobody named here is shown as
// it is, because a newer daemon may black out more.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";

const NAMES: Readonly<Record<string, MessageDescriptor>> = {
  allowed_image_prefixes: msg`Allowed image prefixes`,
  allowed_images: msg`Allowed images`,
  backups_dir: msg`Directory of the backups`,
  check_details: msg`Details of the checks`,
  container_access: msg`Access of containers to addresses of the host`,
  container_names: msg`Names of containers`,
  container_states: msg`States of containers`,
  credentials: msg`Credentials`,
  daemon: msg`Settings of the daemon`,
  dns_servers: msg`DNS servers`,
  extra_origins: msg`Additional browser addresses`,
  image_names: msg`Names of images`,
  install_log_dir: msg`Directory of the installation logs`,
  listen: msg`Address for console and files`,
  log_file: msg`Path of the log file`,
  log_values: msg`Values in the log`,
  macvlan: msg`Macvlan network`,
  macvlan_parent: msg`Network card of the macvlan network`,
  mount_owner_uids: msg`Owners of allowed mounts`,
  mount_roots: msg`Allowed mount directories`,
  node_addresses: msg`Addresses of the node`,
  node_id: msg`ID of the node`,
  panel_origins: msg`Browser addresses of the panel`,
  panel_url: msg`URL of the panel`,
  protected_tuples: msg`Protected addresses and ports`,
  pull_private_allowlist: msg`Private addresses allowed for downloads`,
  registry_auth: msg`Registry sign-in`,
  release_url: msg`Address of the releases`,
  search_skip: msg`Directories the file search skips`,
  servers_dir: msg`Directory of the servers`,
  sftp_listen: msg`Address for SFTP`,
  state_dir: msg`Directory of the daemon`,
  timezone: msg`Time zone of the servers`,
  trusted_proxies: msg`Trusted proxies`,
  update_dir: msg`Directory of the updates`,
  versions: msg`Versions`,
};

/** The readable name of something blacked out, or undefined for an unknown key. */
export function redactionName(i18n: I18n, key: string): string | undefined {
  const name = Object.hasOwn(NAMES, key) ? NAMES[key] : undefined;
  return name === undefined ? undefined : i18n._(name);
}
