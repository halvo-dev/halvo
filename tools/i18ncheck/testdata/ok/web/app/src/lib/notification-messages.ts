import { msg } from "@lingui/core/macro";

export const notificationMessages = {
  backup_failed: msg`The backup of {server_name} failed.`,
  update_available: msg`Halvo {version} is available.`,
};

export const systemBannerMessages = {
  maintenance: msg`The panel is in maintenance mode.`,
  node_guard_failed: msg`{node_count, plural, =0 {The network guard failed on {node_name}.} other {The network guard failed on # nodes.}}`,
};
