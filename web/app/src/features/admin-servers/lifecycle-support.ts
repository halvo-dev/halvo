// TASK-0597: the one switch for the server settings the contract has since
// TASK-0513 and the panel refuses with 422 until TASK-0535: the server's own
// startup line, skip_install on an existing server, crash_overrides, autostart,
// timezone, oom_killer, the network modes host and custom, port_ranges, mount
// targets outside /mnt/, and the node's crash_defaults and default_network.
// A field a real panel refuses is not shown.

/** TASK-0535 sets this to true. */
const PANEL_ACCEPTS_LIFECYCLE: boolean = false;

let mocked = false;

/** Mock builds and tests only: the mocked panel answers the fields. */
export function mockLifecycleSupport(on: boolean): void {
  mocked = on;
}

export function lifecycleSupported(): boolean {
  return PANEL_ACCEPTS_LIFECYCLE || mocked;
}
