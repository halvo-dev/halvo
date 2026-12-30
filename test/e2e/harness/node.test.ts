// Unit tests of the node modes (node --test, no stack; TASK-0027).
//
// Regression tests for the two root causes of the failing M1 E2E run on a
// macOS dev host: halvod needs root on a Linux node from SPEC-0002 on, and
// the macOS host has neither loop devices nor nftables nor (by default) sudo;
// and the container mode's teardown must detach the volumes' loop devices
// before it unmounts the run's ext4 root, or the root stays mounted in
// dockerd's namespace.

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  daemonDirs,
  loopsUnderRoot,
  mountpoints,
  NODE_DEPLOYMENT,
  NODE_HALVOD,
  NODE_IMAGE,
  nodeContainerArgv,
  nodeHost,
  nodeMode,
  nodeRootSetup,
  rootArgv,
  unmountPlan,
} from "./node.ts";

const dirs = daemonDirs("ab12cd34", "/var/tmp");

describe("nodeMode", () => {
  it("uses sudo on Linux and the container on macOS by default", () => {
    assert.equal(nodeMode("linux", {}), "sudo");
    assert.equal(nodeMode("darwin", {}), "container");
    assert.equal(nodeMode("darwin", { HALVO_E2E_NODE: "" }), "container");
  });

  it("never falls back to sudo on macOS", () => {
    assert.throws(() => nodeMode("darwin", { HALVO_E2E_NODE: "sudo" }), /needs a Linux host/);
  });

  it("allows the container mode on Linux as an opt-in", () => {
    assert.equal(nodeMode("linux", { HALVO_E2E_NODE: "container" }), "container");
  });

  it("rejects unknown modes", () => {
    assert.throws(
      () => nodeMode("linux", { HALVO_E2E_NODE: "root" }),
      /must be "sudo" or "container"/,
    );
  });
});

describe("rootArgv", () => {
  it("runs through sudo -n without a shell and passes only DOCKER_HOST and DOCKER_CONFIG", () => {
    const node = nodeHost("sudo", "ab12cd34", "/repo/bin/halvod");
    assert.equal(node.halvod, "/repo/bin/halvod");
    const env = { DOCKER_HOST: "unix:///run/docker.sock", HOME: "/home/runner", DOCKER_CONFIG: "" };
    assert.deepEqual(rootArgv(node, node.halvod, ["run", "--dev"], env), [
      "sudo",
      [
        "-n",
        "--",
        "env",
        "DOCKER_HOST=unix:///run/docker.sock",
        "/repo/bin/halvod",
        "run",
        "--dev",
      ],
    ]);
  });

  it("runs through docker exec in the node container, never sudo", () => {
    const node = nodeHost("container", "ab12cd34", "/repo/bin/halvod");
    assert.equal(node.halvod, NODE_HALVOD);
    const [program, argv] = rootArgv(node, node.halvod, ["run", "--dev"], { DOCKER_HOST: "x" });
    assert.equal(program, "docker");
    assert.deepEqual(argv, ["exec", "halvo-e2e-node-ab12cd34", NODE_HALVOD, "run", "--dev"]);
  });
});

describe("node container", () => {
  const node = nodeHost("container", "ab12cd34", "/repo/bin/halvod");
  const argv = nodeContainerArgv(node, "/var/tmp", "/repo/bin/linux-arm64", "ab12cd34");

  it("shares the VM's network, Docker socket and root base with shared propagation", () => {
    assert.equal(argv.at(-1), NODE_IMAGE);
    assert.ok(argv.includes("--privileged"));
    // SPEC-0004: halvod resolves container PIDs and cgroups like a real node.
    assert.deepEqual(argv.slice(argv.indexOf("--pid"), argv.indexOf("--pid") + 2), [
      "--pid",
      "host",
    ]);
    assert.deepEqual(argv.slice(argv.indexOf("--cgroupns"), argv.indexOf("--cgroupns") + 2), [
      "--cgroupns",
      "host",
    ]);
    assert.deepEqual(argv.slice(argv.indexOf("--network"), argv.indexOf("--network") + 2), [
      "--network",
      "host",
    ]);
    assert.ok(argv.includes("/var/run/docker.sock:/var/run/docker.sock"));
    assert.ok(argv.includes("/var/run/docker/netns:/var/run/docker/netns:ro,rslave"));
    assert.ok(argv.includes("type=bind,src=/var/tmp,dst=/var/tmp,bind-propagation=rshared"));
    assert.ok(argv.includes("type=bind,src=/var/lib/docker,dst=/var/lib/docker,readonly"));
    assert.ok(argv.includes("type=bind,src=/repo/bin/linux-arm64,dst=/opt/halvo,readonly"));
    assert.ok(argv.includes("type=volume,src=halvo-e2e-disk-ab12cd34,dst=/disk"));
  });

  // Task: TASK-0584 AC-01
  it("says that the container stands for the host of halvod", () => {
    assert.equal(NODE_DEPLOYMENT, "HALVOD_DEPLOYMENT=test-host");
    assert.deepEqual(argv.slice(argv.indexOf("--env"), argv.indexOf("--env") + 2), [
      "--env",
      NODE_DEPLOYMENT,
    ]);
  });

  it("creates the missing loop device nodes first, then puts the run's root on its own ext4 (D35)", () => {
    const steps = nodeRootSetup(dirs);
    assert.deepEqual(
      steps.map(([command]) => command),
      ["halvo-e2e-loop-nodes", "truncate", "mkfs.ext4", "install", "mount", "chmod"],
    );
    assert.deepEqual(steps[4], ["mount", ["-o", "loop", "--", "/disk/root.img", dirs.root]]);
  });
});

describe("cleanup order", () => {
  const procMounts = [
    "overlay / overlay rw 0 0",
    `/dev/loop2 ${dirs.root} ext4 rw,relatime 0 0`,
    `/dev/loop3 ${dirs.servers}/srv_a ext4 rw 0 0`,
    `/dev/loop4 ${dirs.servers}/srv_b/deeper ext4 rw 0 0`,
    `/dev/loop5 ${dirs.servers}/srv_b ext4 rw 0 0`,
    "/dev/loop9 /var/tmp/halvo-e2e-other/servers/x ext4 rw 0 0",
    "",
  ].join("\n");

  it("unmounts the volumes deepest first and the root only after them", () => {
    assert.deepEqual(unmountPlan(procMounts, dirs), {
      nested: [`${dirs.servers}/srv_b/deeper`, `${dirs.servers}/srv_a`, `${dirs.servers}/srv_b`],
      root: true,
    });
  });

  it("has no root step when the root is a plain directory (sudo mode)", () => {
    const sudoMounts = procMounts
      .split("\n")
      .filter((l) => !l.startsWith("/dev/loop2 "))
      .join("\n");
    assert.equal(unmountPlan(sudoMounts, dirs).root, false);
  });

  it("detaches only the loop devices of this run", () => {
    const list = [
      `/dev/loop3 ${dirs.volumes}/srv_a.img`,
      "/dev/loop2 /disk/root.img",
      "/dev/loop9 /var/tmp/halvo-e2e-other/volumes/x.img",
      `/dev/loop7 ${dirs.root}-sibling/x.img`,
    ].join("\n");
    assert.deepEqual(loopsUnderRoot(list, dirs), ["/dev/loop3"]);
  });

  it("decodes escaped mountpoints", () => {
    assert.deepEqual(mountpoints("a /var/tmp/with\\040space ext4 rw 0 0\n"), [
      "/var/tmp/with space",
    ]);
  });
});

// SPEC-0011 D43 (TASK-0110): the second node of `task e2e:transfers`.
describe("second node in docker:dind", async () => {
  const {
    rootBase,
    SECOND_NODE_LISTEN,
    SECOND_NODE_MOUNT_ROOT,
    secondNodeContainerArgv,
    secondNodeDirs,
    secondNodeNames,
    secondNodeNet,
    secondNodeRunArgs,
  } = await import("./node.ts");
  const names = secondNodeNames("ab12cd34");
  const net = secondNodeNet(150);

  it("sits on a private /24 of its own, clear of halvod's 172.29.0.0/16 and of home LANs", () => {
    assert.deepEqual(net, {
      subnet: "192.168.150.0/24",
      gateway: "192.168.150.1",
      address: "192.168.150.2",
    });
    for (const bad of [99, 240, 1.5, -1]) assert.throws(() => secondNodeNet(bad));
  });

  it("skips 192.168.178.0/24 and every /24 a host route covers (F9)", async () => {
    const { bridgeOctetFree } = await import("./node.ts");
    const routes = [
      "default via 192.168.1.1 dev eth0 proto dhcp",
      "192.168.150.0/24 dev wlan0 proto kernel scope link src 192.168.150.20",
      "192.168.0.0/22 dev eth1",
      "172.29.0.0/16 dev halvo0",
      "10.8.0.1 dev tun0",
    ].join("\n");
    assert.equal(bridgeOctetFree(178, ""), false);
    assert.equal(bridgeOctetFree(150, routes), false);
    assert.equal(bridgeOctetFree(151, routes), true);
    assert.equal(bridgeOctetFree(2, routes), false, "inside 192.168.0.0/22");
    assert.equal(bridgeOctetFree(200, "192.168.0.0/16 dev br0\n"), false);
    assert.equal(bridgeOctetFree(200, routes), true);
  });

  it("is privileged dind on that bridge: no host network, no Docker socket, binaries read-only", () => {
    const argv = secondNodeContainerArgv(names, net, "/repo/bin/linux-amd64", "ab12cd34");
    assert.ok(argv.includes("--privileged"));
    assert.deepEqual(argv.slice(argv.indexOf("--network"), argv.indexOf("--network") + 2), [
      "--network",
      names.network,
    ]);
    assert.ok(!argv.includes("host"), "own network namespace (nft table, halvo network)");
    assert.ok(!argv.some((a) => a.includes("docker.sock")), "its own dockerd, not the host's");
    assert.equal(argv[argv.indexOf(NODE_DEPLOYMENT) - 1], "--env");
    assert.ok(argv.includes("type=bind,src=/repo/bin/linux-amd64,dst=/opt/halvo,readonly"));
    assert.equal(argv.at(-1), "halvo/e2e-node2:local");
  });

  it("keeps its root apart from the first node's, so neither cleanup touches the other's loops", () => {
    const dirs = secondNodeDirs("ab12cd34");
    assert.ok(!dirs.root.startsWith(rootBase()), dirs.root);
    assert.ok(
      !SECOND_NODE_MOUNT_ROOT.startsWith(dirs.root),
      "the mount root is outside Halvo's dirs (D33)",
    );
  });

  it("runs halvod with --dev on a loopback TLS listener and a mount root", () => {
    const args = secondNodeRunArgs(secondNodeDirs("ab12cd34"), 1000, 1000, ["img:a"]);
    const value = (flag: string) => args[args.indexOf(flag) + 1];
    assert.equal(value("--listen"), SECOND_NODE_LISTEN);
    assert.match(SECOND_NODE_LISTEN, /^127\.0\.0\.1:\d+$/);
    assert.ok(
      args.includes("--tls-cert") && args.includes("--tls-key"),
      "a data-path certificate (D40)",
    );
    assert.equal(value("--mount-root"), SECOND_NODE_MOUNT_ROOT);
    // A root-owned copy: halvod refuses a pinned binary the runner owns.
    assert.equal(value("--restic-path"), "/srv/halvo-e2e-n2/bin/restic");
    assert.equal(value("--allowed-image"), "img:a");
    assert.equal(args.at(-1), "--dev");
  });
});

// TASK-0431: run 47435134130 failed "halvod in the second node exited
// (status unknown)" while halvod ran: the first liveness check ran `pidof`
// before `docker exec` had started halvod.
describe("second node liveness", async () => {
  const { node2Exited, node2KillArgs } = await import("./node.ts");

  it("is alive while this process's docker exec is attached, also before halvod is visible", () => {
    assert.deepEqual(node2Exited({}, undefined), { exited: false });
    assert.deepEqual(node2Exited({}, 898), { exited: false });
  });

  it("has exited once docker exec returned, with halvod's status", () => {
    assert.deepEqual(node2Exited({ exit: 1 }, undefined), { exited: true, status: 1 });
    assert.deepEqual(node2Exited({ exit: "SIGKILL" }, 898), { exited: true, status: "SIGKILL" });
  });

  it("asks the process table only in a process that did not start halvod", () => {
    assert.deepEqual(node2Exited(undefined, 898), { exited: false });
    assert.deepEqual(node2Exited(undefined, undefined), {
      exited: true,
      status: "status unknown",
    });
  });

  it("signals with BusyBox kill arguments and only a process ID", () => {
    assert.deepEqual(node2KillArgs("TERM", 898), ["-TERM", "898"]);
    assert.deepEqual(node2KillArgs("KILL", 898), ["-KILL", "898"]);
    for (const pid of [0, -1, 1.5, Number.NaN]) {
      assert.throws(() => node2KillArgs("TERM", pid), /not a process ID/);
    }
  });
});
