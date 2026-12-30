// The NodeLink v1.13 flow (TASK-0674, specs/nodelink-v113.spec.ts): what the
// daemon and the node need for the features of v1.13, and the eggs that use
// them.
//
// The flow restarts the run's daemon with the flags of an operator who allows
// the new features (daemonRunArgs in harness/daemon.ts reads `state.v113`).
// The flags give their consent, not a value that would lock a setting: that
// is why --sftp-listen is left out, so that the panel can move the listener.
//
// No shell of the harness: every command runs through harness/proc.ts. The
// shell of the flow is the one in the containers.

import { join } from "node:path";
import { rootArgv } from "./node.ts";
import { capture, run } from "./proc.ts";
import { E2E_DIR, type RunState } from "./run-state.ts";

/** The image of the shell mode servers (test/e2e/images/shell). */
export const SHELL_IMAGE = "halvo/e2e-shell:local";
const TEST_SERVER = "halvo/test-server:m1";
const INSTALLER = "halvo/test-installer:m2";

/** The address of the SFTP listener that `--dev` picks without --sftp-listen. */
export const DEFAULT_SFTP_LISTEN = "127.0.0.1:2022";

/** What the operator of the node allows in this flow. */
export interface V113Flags {
  /** A Docker network of the node (--custom-network). */
  customNetwork: string;
  /** --allow-data-mount-targets; the last restart of the flow leaves it out. */
  dataMountTargets: boolean;
}

/** The Docker network of this run, named after its compose project. */
export const customNetworkName = (state: Pick<RunState, "composeProject">): string =>
  `${state.composeProject}-v113`;

/** The --mount-root of the run and the directory that the flow mounts. */
export const mountRoot = (state: RunState) => join(state.daemonDirs.root, "mounts");
export const mountSource = (state: RunState) => join(mountRoot(state), "arenas");
export const MOUNT_FILE = "arena.txt";

/**
 * Whether the node can have admin mounts: halvod takes --mount-root only in
 * the host's mount namespace, which the node container of macOS is not in.
 */
export const canMount = (state: Pick<RunState, "node">) => state.node.mode === "sudo";

/** The flags that `daemonRunArgs` adds for the flow (pure, unit-tested). */
export function v113Args(state: RunState, flags: V113Flags): string[] {
  return [
    "--allowed-image",
    SHELL_IMAGE,
    // The node reaches the panel on its own loopback, so the daemon must not
    // offer the mode in spite of the flag.
    "--allow-host-network",
    "--custom-network",
    flags.customNetwork,
    ...(canMount(state)
      ? [
          "--mount-root",
          mountRoot(state),
          "--mount-staging-dir",
          join(state.daemonDirs.root, "mount-staging"),
          ...(flags.dataMountTargets ? ["--allow-data-mount-targets"] : []),
        ]
      : []),
  ];
}

const LOG = "v113.log";

const asRoot = (state: RunState, command: string, args: readonly string[]): Promise<string> => {
  const [program, argv] = rootArgv(state.node, command, args);
  return capture(program, argv, { log: LOG, timeoutMs: 60_000 });
};

/** Builds the image, and creates the Docker network and the mount source. */
export async function prepareV113(state: RunState): Promise<void> {
  await run("docker", ["build", "--tag", SHELL_IMAGE, join(E2E_DIR, "images", "shell")], {
    log: "build.log",
    timeoutMs: 5 * 60_000,
  });
  await run("docker", ["network", "create", "--driver", "bridge", customNetworkName(state)], {
    log: LOG,
    timeoutMs: 60_000,
  });
  const source = mountSource(state);
  for (const dir of [mountRoot(state), source]) {
    await asRoot(state, "install", ["-d", "-m", "0755", "-o", "root", "-g", "root", "--", dir]);
  }
  // Any content does; a new one for each run cannot be left from another.
  await asRoot(state, "cp", ["--", RANDOM_UUID, join(source, MOUNT_FILE)]);
  await asRoot(state, "chmod", ["0644", "--", join(source, MOUNT_FILE)]);
}

/** Removes the run's Docker network; nothing when there is none. */
export async function removeCustomNetwork(state: RunState): Promise<void> {
  const name = customNetworkName(state);
  const found = await capture(
    "docker",
    ["network", "ls", "--quiet", "--filter", `name=^${name}$`],
    { log: LOG, timeoutMs: 30_000 },
  );
  if (found.trim() === "") return;
  await run("docker", ["network", "rm", name], { log: LOG, timeoutMs: 60_000 });
}

/** A file of the node as root sees it, without the line break at its end. */
export const readOnNode = async (state: RunState, path: string): Promise<string> =>
  (await asRoot(state, "cat", ["--", path])).trimEnd();

// --- a restart of the host ----------------------------------------------------

const RANDOM_UUID = "/proc/sys/kernel/random/uuid";
const BOOT_ID = "/proc/sys/kernel/random/boot_id";

/**
 * Shows the daemon another boot ID, as after a restart of the host, and
 * returns how to take that back. A mount over the kernel's file, in the mount
 * namespace of the daemon: the file itself cannot be written.
 */
export async function newBootID(state: RunState): Promise<() => Promise<void>> {
  const file = join(state.daemonDirs.root, "boot-id");
  await asRoot(state, "cp", ["--", RANDOM_UUID, file]);
  await asRoot(state, "mount", ["--bind", "--", file, BOOT_ID]);
  return async () => {
    await asRoot(state, "umount", ["--", BOOT_ID]);
  };
}

/** The running containers of a server: its own and, in the custom mode, its network sandbox. */
export async function runningContainers(serverId: string): Promise<string[]> {
  const ids: string[] = [];
  for (const label of ["halvo.server_id", "halvo.netns_for"]) {
    const out = await capture(
      "docker",
      ["ps", "--quiet", "--no-trunc", "--filter", `label=${label}=${serverId}`],
      { log: LOG, timeoutMs: 30_000 },
    );
    ids.push(...out.split("\n").filter((l) => l.trim() !== ""));
  }
  return ids.sort();
}

/** Ends what still runs of these servers, as a host that goes down does. */
export async function killContainers(serverIds: readonly string[]): Promise<void> {
  const ids = (await Promise.all(serverIds.map(runningContainers))).flat();
  if (ids.length > 0) {
    await run("docker", ["kill", "--", ...ids], { log: LOG, timeoutMs: 60_000 });
  }
}

// --- the eggs -------------------------------------------------------------------

/** Text that a shell would run if it ever read the value of a variable as code. */
export const HOSTILE_MOTTO = "$(echo evaluated) `echo evaluated`; exit 7";

/** The file in which a shell server notes the signal that stopped it. */
export const STOPPED_BY = "stopped-by.txt";

/** One line of the image of Hytale's server, with a code that signs nobody in. */
export const HYTALE_CODE = "ABCD-EFGH";
export const HYTALE_LINE = `Visit https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=${HYTALE_CODE} to authorize this server.`;

/**
 * The startup line of the shell servers: it answers the console like the test
 * server does (`echo: <line>`, `cat <file>`), ends on `exit <code>`, and notes
 * the signal that stopped it.
 */
export const SHELL_LINE = [
  `for s in QUIT ABRT TERM INT; do trap "echo SIG$s > ${STOPPED_BY}; exit 0" $s; done`,
  'echo "motto {{var.MOTTO}}"',
  'echo "zone $TZ"',
  'echo "Halvo shell server ready"',
  'while read -r line; do echo "echo: $line"; case "$line" in "cat "*) cat "${line#cat }";; "exit "*) exit "${line#exit }";; esac; done',
].join("; ");

/** What the installer writes outside the server's directory, and what it leaves there. */
const INSTALL_SCRIPT = `set -e
mkdir -p /opt/tool
echo v113 > /opt/tool/version
cp /opt/tool/version /mnt/server/tool-version.txt
mkdir -p /mnt/server/maps
printf 'bind=0.0.0.0:1000\\nslots=8\\n' > /mnt/server/maps/harbour.cfg
head -c 3145728 /dev/urandom > /mnt/server/world.bin
`;

const variable = (envName: string, name: string, value: string) => ({
  env_name: envName,
  name,
  description: "",
  default: value,
  user_access: "write",
  rules: {
    type: "string",
    required: false,
    min_length: null,
    max_length: 128,
    patterns: [],
    minimum: null,
    maximum: null,
    true_value: null,
    false_value: null,
    values: [],
  },
});

const egg = (name: string, description: string) => ({
  format: "halvo.egg/v1",
  name,
  author: "Halvo E2E",
  description,
  tags: ["halvo-test"],
  features: [] as string[],
  default_port: 25565,
  stop_timeout_seconds: 30,
  startup_timeout_seconds: 60,
  config_files: [] as unknown[],
  install: null as unknown,
  variables: [] as unknown[],
  file_denylist: [],
});

/**
 * Shell mode, a writable installer, a config file whose name comes from a
 * variable, an edit that changes a part of a value, the image's own stop
 * signal and Hytale's sign-in.
 */
export const shellEgg = () => ({
  ...egg("Halvo v1.13 shell server", "Shell mode test egg of the NodeLink v1.13 flow."),
  features: ["hytale_oauth"],
  images: [{ label: "Shell", ref: SHELL_IMAGE }],
  startup_mode: "shell",
  startup: [{ label: "Default", argv: [SHELL_LINE] }],
  stop: { kind: "native", signal: null, command: null },
  started: { substrings: ["Halvo shell server ready"], regexes: [], strip_ansi: true },
  config_files: [
    {
      path: "maps/{{var.MAP}}.cfg",
      path_template: true,
      parser: "properties",
      create: false,
      edits: [
        {
          key: "bind",
          value: "$1:{{server.container_port}}",
          type: "string",
          when_current_equals: null,
          when_current_matches: "^([0-9.]+):[0-9]+$",
        },
        {
          key: "slots",
          value: "99",
          type: "string",
          when_current_equals: null,
          when_current_matches: "^[a-z]+$",
        },
      ],
    },
  ],
  install: {
    image: INSTALLER,
    shell: "ash",
    script: INSTALL_SCRIPT,
    timeout_seconds: 120,
    rootfs: "writable",
  },
  variables: [variable("MOTTO", "Motto", "none"), variable("MAP", "Map", "harbour")],
});

/** The same shell line, stopped with SIGABRT, which only a node with v1.13 can send. */
export const abortEgg = () => ({
  ...egg("Halvo v1.13 abort server", "SIGABRT test egg of the NodeLink v1.13 flow."),
  images: [{ label: "Shell", ref: SHELL_IMAGE }],
  startup_mode: "shell",
  startup: [{ label: "Default", argv: [SHELL_LINE] }],
  stop: { kind: "signal", signal: "SIGABRT", command: null },
  started: { substrings: ["Halvo shell server ready"], regexes: [], strip_ansi: true },
  variables: [variable("MOTTO", "Motto", "none")],
});

/** The test server, stopped with SIGKILL. */
export const killEgg = () => ({
  ...egg("Halvo v1.13 kill server", "SIGKILL test egg of the NodeLink v1.13 flow."),
  images: [{ label: "Test server", ref: TEST_SERVER }],
  startup: [{ label: "Default", argv: ["/halvo-test-server"] }],
  stop: { kind: "signal", signal: "SIGKILL", command: null },
  started: { substrings: ["Halvo test server ready"], regexes: [], strip_ansi: true },
});
