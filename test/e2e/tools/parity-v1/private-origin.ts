// TASK-0609: a web server at a private address of the node's network, for the
// remote downloads an administrator allows (SPEC-0014 D78).
//
// A download never reaches loopback, an address of the node itself or a
// Docker network, listed or not. So the origin is none of those: it runs in
// a network namespace of its own, and a veth pair of its own /30 joins it to
// the node. The images are the ones the suite has already; nothing is
// installed on the host. Removing the container removes both ends, a moment
// later, so a start first deletes a link that is still there.
//
// It answers https too, on a port of its own: nodenet (tools/nodenet) ends TLS
// in front of the web server, with a certificate that it makes in the
// container. Who wants to reach it there has to trust that certificate.

import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { capture, run } from "../../harness/proc.ts";
import { readState, runDir } from "../../harness/run-state.ts";
import { buildNodenet } from "./node-address.ts";

const IMAGE = "halvo/test-installer:m2";
const NAME = "halvo-e2e-private-origin";
/** The node's end; at most 15 characters. */
const LINK = "halvo-e2e-orig";

export const ORIGIN = {
  /** Both ends of the link. */
  network: "10.231.77.0/30",
  /** The node's own end: inside `network`, and never a target. */
  node: "10.231.77.1",
  host: "10.231.77.2",
  port: 8080,
  tlsPort: 8443,
  /** What /server-pack.txt answers. */
  body: "a server pack from the local network\n",
};

export const originURL = (path: string) => `http://${ORIGIN.host}:${ORIGIN.port}${path}`;
export const tlsOriginURL = (path: string) => `https://${ORIGIN.host}:${ORIGIN.tlsPort}${path}`;
/** Redirects `hops` times before it answers with `ORIGIN.body`. */
export const redirectURL = (hops: number) => originURL(`/cgi-bin/hop?${hops}`);

const SERVE = `
set -eu
mkdir -p /tmp/www/cgi-bin
printf '%s' "$BODY" > /tmp/www/server-pack.txt
cat > /tmp/www/cgi-bin/hop <<'CGI'
#!/bin/sh
if [ "$QUERY_STRING" -gt 1 ]; then
  printf 'Status: 302 Found\\r\\nLocation: /cgi-bin/hop?%s\\r\\n\\r\\n' "$((QUERY_STRING - 1))"
else
  printf 'Status: 302 Found\\r\\nLocation: /server-pack.txt\\r\\n\\r\\n'
fi
CGI
chmod 755 /tmp/www/cgi-bin/hop
exec httpd -f -p ${ORIGIN.port} -h /tmp/www
`;

// busybox ip ignores a peer's name, so it is read back from "<link>@<peer>:".
const JOIN = `
set -eu
ip link del ${LINK} 2>/dev/null || true
ip link add ${LINK} type veth
peer=$(ip -o link show ${LINK} | sed 's/.*${LINK}@\\([^:]*\\):.*/\\1/')
ip link set "$peer" netns "$ORIGIN_PID"
ip addr add ${ORIGIN.node}/30 dev ${LINK}
ip link set ${LINK} up
nsenter -t "$ORIGIN_PID" -n ip addr add ${ORIGIN.host}/30 dev "$peer"
nsenter -t "$ORIGIN_PID" -n ip link set "$peer" up
`;

const opts = { log: "private-origin.log", timeoutMs: 60_000 };

export async function stopPrivateOrigin(): Promise<void> {
  await run("docker", ["rm", "--force", "--volumes", NAME], opts);
}

/** Starts the origin; `stopPrivateOrigin` ends it. */
export async function startPrivateOrigin(): Promise<void> {
  await stopPrivateOrigin();
  await run(
    "docker",
    [
      ...["run", "--detach", "--name", NAME, "--network", "none", "--cap-drop", "ALL"],
      ...["--env", `BODY=${ORIGIN.body}`, "--entrypoint", "sh", IMAGE, "-c", SERVE],
    ],
    opts,
  );
  try {
    const pid = (
      await capture("docker", ["inspect", "--format", "{{.State.Pid}}", NAME], opts)
    ).trim();
    if (!/^[1-9]\d*$/.test(pid)) throw new Error(`the private origin does not run (pid ${pid})`);
    await run(
      "docker",
      [
        ...["run", "--rm", "--network", "host", "--pid", "host", "--userns", "host"],
        ...["--user", "0", "--privileged", "--env", `ORIGIN_PID=${pid}`],
        ...["--entrypoint", "sh", IMAGE, "-c", JOIN],
      ],
      opts,
    );
  } catch (err) {
    await stopPrivateOrigin();
    throw err;
  }
}

/**
 * Lets the running origin answer https; returns the PEM file of its
 * certificate on the node.
 */
export async function serveTLS(): Promise<string> {
  await run("docker", ["cp", await buildNodenet(), `${NAME}:/tmp/nodenet`], opts);
  await run(
    "docker",
    ["exec", NAME, "/tmp/nodenet", "cert", "-dir", "/tmp", "-name", "origin", "-ip", ORIGIN.host],
    opts,
  );
  await run(
    "docker",
    [
      ...["exec", "--detach", NAME, "/tmp/nodenet", "tls"],
      ...["-listen", `0.0.0.0:${ORIGIN.tlsPort}`, "-connect", `127.0.0.1:${ORIGIN.port}`],
      ...["-cert", "/tmp/origin.crt", "-key", "/tmp/origin.key"],
    ],
    opts,
  );
  // In sudo mode the node reads the run directory.
  const file = join(runDir(), "private-origin.crt");
  writeFileSync(file, await capture("docker", ["exec", NAME, "cat", "/tmp/origin.crt"], opts));
  const { container } = readState().node;
  if (container === undefined) return file;
  await run("docker", ["cp", file, `${container}:/etc/halvo-e2e-origin.crt`], opts);
  return "/etc/halvo-e2e-origin.crt";
}
