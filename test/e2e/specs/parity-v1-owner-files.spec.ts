// TASK-0609: files of a server owner on the real daemon.
//
// What only the real stack shows: a link made with OpenSSH's sftp is
// followed by the server's own process and never leaves its folder; the
// files an egg protects are still on the node's disk after their folder was
// deleted; the node itself refuses a file above its upload limit; archives
// of the new formats come out as they went in; and a download from the local
// network reaches exactly the address an administrator allows. The file
// manager, SFTP logins, the denylist per operation and public downloads are
// m3-files.spec.ts and parity-flow.spec.ts.

import { execFileSync } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { gunzipSync, gzipSync, zstdCompressSync } from "node:zlib";
import { sudoPassword } from "../harness/auth.ts";
import type { FilesToken } from "../harness/files.ts";
import {
  entryNames,
  type FileOperation,
  filesToken,
  fsFetch,
  getSftpDetails,
  listEntries,
  problem,
  q,
  readContent,
  type SftpDetails,
  sftpTarget,
  waitForOperation,
} from "../harness/files.ts";
import { expect, expectNoAxeViolations, type Session, test } from "../harness/fixtures.ts";
import { ok } from "../harness/network.ts";
import { consoleProbe } from "../harness/scheddb.ts";
import {
  dialogConfirm,
  fileActions,
  fileDialog,
  routes,
  rowAction,
  submitDialog,
} from "../harness/ui.ts";
import { daemonBuildTags, restartDaemon } from "../tools/parity-v1/admin-node.ts";
import { OpenSSH } from "../tools/parity-v1/openssh.ts";
import {
  ORIGIN,
  originURL,
  redirectURL,
  serveTLS,
  startPrivateOrigin,
  stopPrivateOrigin,
  tlsOriginURL,
} from "../tools/parity-v1/private-origin.ts";
import {
  adminSession,
  cleanUp,
  importTestEgg,
  nodeId,
  onNodeDisk,
  ownerSession,
  readyServer,
  type Schemas,
  startServer,
  url,
} from "../tools/parity-v1/stack.ts";

const KEYS = "/api/client/account/ssh-keys";
const MIB = 1024 * 1024;

/** The archives of the daemon's own tests: Node cannot write 7z or rar. */
const ARCHIVES = fileURLToPath(
  new URL("../../../internal/daemon/archive/testdata/", import.meta.url),
);

/** What Node cannot write: `{"difficulty":"hard"}` from bzip2 and `{"level":"flat"}` from xz. */
const BZIP2 = "QlpoOTFBWSZTWQVehYMAAAmZgBAAABAtZBYqIAAiEyaNPU8oKYAAKnWb52YEYpAlev4u5IpwoSAKvQsG";
const XZ =
  "/Td6WFoAAATm1rRGBMAUECEBFgAAAAAAAAAAAEEgRR8BAA97ImxldmVsIjoiZmxhdCJ9AFzbbGJu99t1AAEwELyTd+IftvN9AQAAAAAEWVo=";

const servers: string[] = [];
const eggs: string[] = [];

const post = (token: FilesToken, path: string, body: unknown) =>
  fsFetch(token, path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });

async function mkdir(token: FilesToken, path: string): Promise<void> {
  expect((await post(token, "/directories", { path })).status, `create ${path}`).toBe(201);
}

const upload = (token: FilesToken, path: string, body: string | Uint8Array) =>
  fsFetch(token, `/content?path=${q(path)}&mode=create`, {
    method: "PUT",
    headers: { "Content-Type": "application/octet-stream" },
    body: new Uint8Array(Buffer.from(body)),
  });

async function put(
  token: FilesToken,
  files: Readonly<Record<string, string | Uint8Array>>,
): Promise<void> {
  for (const [path, body] of Object.entries(files)) {
    expect((await upload(token, path, body)).status, `write ${path}`).toBe(201);
  }
}

/** Starts a file operation and returns it once it succeeded. */
async function operation(token: FilesToken, path: string, body: unknown): Promise<FileOperation> {
  const res = await post(token, path, body);
  if (res.status !== 202) expect(await problem(res), path).toEqual({ status: 202 });
  const done = await waitForOperation(token, ((await res.json()) as FileOperation).id);
  expect(done, `${path} ${JSON.stringify(body)}`).toMatchObject({
    state: "succeeded",
    error_type: null,
  });
  return done;
}

const nodeSettings = async (admin: Session): Promise<Schemas["NodeSettings"]> => {
  const node = await ok<Schemas["Node"]>(
    admin.page,
    url(),
    "GET",
    `/api/application/nodes/${nodeId()}`,
    200,
  );
  if (node.settings === undefined) throw new Error("the node has no settings");
  return node.settings;
};

const changeNode = (admin: Session, change: Partial<Schemas["NodeSettingsUpdate"]>) =>
  ok<Schemas["Node"]>(admin.page, url(), "PATCH", `/api/application/nodes/${nodeId()}`, 200, {
    disk_overallocation_percent: null,
    memory_overallocation_percent: null,
    reserved_shared_cores: null,
    memory_reserve_mib: null,
    ...change,
  });

const writeToken = (session: Session, id: string) => filesToken(session.page, url(), id, "write");
const readToken = (session: Session, id: string) => filesToken(session.page, url(), id, "read");

test.afterAll(async ({ openSession }) => {
  await cleanUp(await adminSession(openSession, "owner-files-clean"), {
    servers,
    eggs,
  });
});

// AC: SPEC-0003 AC-56
test("links made with OpenSSH stay inside the server and work for its process", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-files-links-admin");
  const owner = await ownerSession(openSession, "owner-files-links");
  const id = await readyServer(admin, "parity-files-links");
  servers.push(id);
  const token = await writeToken(owner, id);
  await mkdir(token, "shared");
  await mkdir(token, "world");
  await put(token, { "shared/motd.txt": "one text for every world\n" });

  const { details } = await getSftpDetails(owner.page, id);
  const target = sftpTarget(details as SftpDetails);
  const ssh = await OpenSSH.create();
  let keyId: string | undefined;
  try {
    await sudoPassword(owner, "owner-password");
    keyId = (
      await ok<Schemas["SshKey"]>(owner.page, url(), "POST", KEYS, 201, {
        name: "E2E OpenSSH",
        public_key: ssh.publicKey,
      })
    ).id;
    await ssh.trust(target);

    await test.step("a relative and an absolute target become links in the server", async () => {
      const made = await ssh.batch(target, [
        "ln -s ../shared/motd.txt world/motd.txt",
        "ln -s /shared world/shared",
      ]);
      expect(made.code, made.stderr).toBe(0);
      const { entries } = await listEntries(await readToken(owner, id), "world");
      expect(entries.map((e) => [e.name, e.type]).sort()).toEqual([
        ["motd.txt", "symlink"],
        ["shared", "symlink"],
      ]);
    });

    await test.step("the server's process reads through both", async () => {
      await startServer(owner, id);
      for (const path of ["world/motd.txt", "world/shared/motd.txt"]) {
        expect(
          await consoleProbe(owner.page, id, `cat ${path}`, /^(one text|cat failed)/),
          path,
        ).toBe("one text for every world");
      }
    });

    await test.step("a target outside, through a link or missing makes no link", async () => {
      for (const outside of [
        "../../../etc/passwd",
        "../world/../../escape",
        "/world/shared/motd.txt",
        "/etc/passwd",
      ]) {
        const refused = await ssh.batch(target, [`ln -s ${outside} world/bad`]);
        expect(refused.code, `ln -s ${outside}`).not.toBe(0);
        expect(refused.stderr, `ln -s ${outside}`).toMatch(/symlink|link/i);
      }
      expect((await entryNames(await readToken(owner, id), "world")).sort()).toEqual([
        "motd.txt",
        "shared",
      ]);
    });
  } finally {
    ssh.close();
    if (keyId !== undefined) await ok(owner.page, url(), "DELETE", `${KEYS}/${keyId}`, 204);
  }
});

test("deleting a folder keeps the files the egg protects and names them", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-files-kept-admin");
  const owner = await ownerSession(openSession, "owner-files-kept");
  const egg = await importTestEgg(admin, "Parity protected files", {
    file_denylist: ["*.key"],
  });
  eggs.push(egg.id);
  const id = await readyServer(admin, "parity-files-kept", { egg_id: egg.id });
  servers.push(id);
  // The token of an administrator may write a protected file.
  const token = await writeToken(admin, id);
  for (const path of ["modpack", "modpack/config", "modpack/mods"]) await mkdir(token, path);
  await put(token, {
    "modpack/readme.txt": "read me\n",
    "modpack/config/license.key": "protected\n",
    "modpack/config/options.txt": "a=1\n",
    "modpack/mods/one.jar": "jar\n",
  });

  await owner.page.goto(routes.files(id));
  await rowAction(owner.page, "modpack", fileActions.delete);
  await fileDialog(owner.page).getByRole("button", { name: dialogConfirm.delete }).click();
  const kept = owner.page.getByRole("alert").filter({ hasText: "Not everything was deleted" });
  await expect(kept.getByRole("region", { name: "Kept files" }).getByRole("listitem")).toHaveText([
    "modpack/config/license.key",
  ]);
  await expectNoAxeViolations(owner.page, "a partly deleted folder");
  expect(await owner.cspViolations()).toEqual([]);

  expect(await onNodeDisk(id, "modpack/config/license.key"), "the protected file").toBe(true);
  for (const path of ["modpack/readme.txt", "modpack/config/options.txt", "modpack/mods"]) {
    expect(await onNodeDisk(id, path), path).toBe(false);
  }
});

test("the node refuses a file above its upload limit", async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-files-limit-admin");
  const owner = await ownerSession(openSession, "owner-files-limit");
  const id = await readyServer(admin, "parity-files-limit");
  servers.push(id);
  const before = (await nodeSettings(admin)).upload_limit_mib ?? 0;
  const token = await writeToken(owner, id);

  await changeNode(admin, { upload_limit_mib: 1 });
  try {
    let attempt = 0;
    await expect
      .poll(
        async () => await problem(await upload(token, `big-${++attempt}`, Buffer.alloc(MIB + 1))),
        {
          message: "the limit reaches the node",
          timeout: 30_000,
          intervals: [250, 500, 1000],
        },
      )
      .toEqual({ status: 413, code: "file_too_large" });
    expect((await upload(token, "exactly.bin", Buffer.alloc(MIB))).status).toBe(201);
    expect(await entryNames(await readToken(owner, id), ".")).not.toContain(`big-${attempt}`);

    await owner.page.goto(routes.files(id));
    await expect(owner.page.getByText(/^At most 1.* per file\.$/)).toBeVisible();
  } finally {
    await changeNode(admin, { upload_limit_mib: before });
  }
  await expect
    .poll(async () => (await upload(token, "after.bin", Buffer.alloc(MIB + 1))).status, {
      message: "the old limit is back",
      timeout: 30_000,
      intervals: [250, 500, 1000],
    })
    .toBe(201);
});

// Task: TASK-0771 AC-04
// AC: SPEC-0003 AC-56
test("the new archive formats come out as they went in, also into an existing folder", async ({
  openSession,
}) => {
  const admin = await adminSession(openSession, "owner-files-archives-admin");
  const owner = await ownerSession(openSession, "owner-files-archives");
  const id = await readyServer(admin, "parity-files-archives");
  servers.push(id);
  const token = await writeToken(owner, id);
  const region = randomBytes(3 * MIB);
  for (const path of ["world", "world/region", "restored"]) await mkdir(token, path);
  await put(token, {
    "world/level.txt": "level of the archive\n",
    "world/region/r.0.0.mca": region,
  });

  const restored = async (dir: string) => {
    const read = await readToken(owner, id);
    expect((await readContent(read, `${dir}/world/level.txt`)).toString()).toBe(
      "level of the archive\n",
    );
    expect(
      (await readContent(read, `${dir}/world/region/r.0.0.mca`)).equals(region),
      `the region file in ${dir}`,
    ).toBe(true);
  };

  await test.step("tar.xz, written and read by the node", async () => {
    await operation(token, "/archives", {
      paths: ["world"],
      destination: "world.tar.xz",
      format: "tar.xz",
    });
    const magic = (await readContent(await readToken(owner, id), "world.tar.xz")).subarray(0, 6);
    expect(magic.toString("hex"), "a real xz stream").toBe("fd377a585a00");
    await operation(token, "/extractions", {
      path: "world.tar.xz",
      destination: "from-xz",
    });
    await restored("from-xz");
  });

  await test.step("tar.bz2, written and read by the node", async () => {
    await operation(token, "/archives", {
      paths: ["world"],
      destination: "world.tar.bz2",
      format: "tar.bz2",
    });
    const magic = (await readContent(await readToken(owner, id), "world.tar.bz2")).subarray(0, 3);
    expect(magic.toString("latin1"), "a real bzip2 stream").toBe("BZh");
    await operation(token, "/extractions", {
      path: "world.tar.bz2",
      destination: "from-bz2",
    });
    await restored("from-bz2");
  });

  await test.step("tar.zst, packed elsewhere", async () => {
    await operation(token, "/archives", {
      paths: ["world"],
      destination: "world.tar.gz",
      format: "tar.gz",
    });
    const tar = gunzipSync(await readContent(await readToken(owner, id), "world.tar.gz"));
    await put(token, { "world.tar.zst": zstdCompressSync(tar) });
    await operation(token, "/extractions", {
      path: "world.tar.zst",
      destination: "from-zst",
    });
    await restored("from-zst");
  });

  await test.step("a merge replaces what is in the archive and keeps the rest", async () => {
    await mkdir(token, "restored/world");
    await put(token, {
      "restored/world/level.txt": "an older level\n",
      "restored/world/notes.txt": "mine\n",
    });
    await operation(token, "/extractions", {
      path: "world.tar.xz",
      destination: "restored",
      mode: "merge",
    });
    await restored("restored");
    expect(
      (await readContent(await readToken(owner, id), "restored/world/notes.txt")).toString(),
    ).toBe("mine\n");
  });

  await test.step("a single compressed file is unpacked beside the others", async () => {
    const singles: [name: string, packed: Uint8Array, content: string][] = [
      ["map.json.zst", zstdCompressSync(Buffer.from('{"spawn":[0,64,0]}')), '{"spawn":[0,64,0]}'],
      ["latest.log.gz", gzipSync("[10:00:00] Done\n"), "[10:00:00] Done\n"],
      ["rules.json.bz2", Buffer.from(BZIP2, "base64"), '{"difficulty":"hard"}'],
      ["world.json.xz", Buffer.from(XZ, "base64"), '{"level":"flat"}'],
    ];
    for (const [name, packed, content] of singles) {
      await put(token, { [name]: packed });
      await operation(token, "/extractions", {
        path: name,
        destination: "restored",
        mode: "merge",
      });
      const unpacked = `restored/${name.slice(0, name.lastIndexOf("."))}`;
      expect((await readContent(await readToken(owner, id), unpacked)).toString(), name).toBe(
        content,
      );
    }
  });
});

/** Extracts an archive the way an owner does and returns its row under "File operations". */
async function extractInTheBrowser(session: Session, archive: string, destination: string) {
  await rowAction(session.page, archive, fileActions.extract);
  await submitDialog(session.page, destination, dialogConfirm.extract);
  return session.page
    .getByRole("region", { name: "File operations" })
    .getByRole("listitem")
    .filter({ hasText: archive });
}

// AC: SPEC-0003 AC-56
test("a 7z and a rar are extracted on the node", async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-files-7z-admin");
  const owner = await ownerSession(openSession, "owner-files-7z");
  const id = await readyServer(admin, "parity-files-7z");
  servers.push(id);
  await put(await writeToken(owner, id), {
    "world.7z": readFileSync(`${ARCHIVES}7z/lzma2.7z`),
    "plugins.rar": readFileSync(`${ARCHIVES}rar/rar5-compressed.rar`),
    "older.rar": readFileSync(`${ARCHIVES}rar/rar4-compressed.rar`),
  });
  await owner.page.goto(routes.files(id));

  await test.step("7z, with the content of the folder it was made from", async () => {
    const row = await extractInTheBrowser(owner, "world.7z", "from-7z");
    await expect(row).toHaveAttribute("data-state", "succeeded", { timeout: 60_000 });
    const read = await readToken(owner, id);
    for (const path of ["top/README.txt", "top/bin/run.sh", "top/ünïcödé.txt", "top/data.bin"]) {
      const packed = execFileSync("tar", ["-xOf", `${ARCHIVES}tree-gnu.tar`, path]);
      expect((await readContent(read, `from-7z/${path}`)).equals(packed), path).toBe(true);
    }
  });

  await test.step("rar", async () => {
    const row = await extractInTheBrowser(owner, "plugins.rar", "from-rar");
    await expect(row).toHaveAttribute("data-state", "succeeded", { timeout: 60_000 });
    const content = await readContent(await readToken(owner, id), "from-rar/test.bin");
    expect(createHash("sha256").update(content).digest("hex")).toBe(
      "588870a2dade35c2650fbb7898c9a9c7f21fce7c281198604e8d0c9737f2c375",
    );
    const older = await extractInTheBrowser(owner, "older.rar", "from-rar4");
    await expect(older).toHaveAttribute("data-state", "succeeded", { timeout: 60_000 });
    const reset = await readContent(await readToken(owner, id), "from-rar4/lowdist-reset.bin");
    expect(createHash("sha256").update(reset).digest("hex")).toMatch(/^353d5f7a/);
  });
  expect(await owner.cspViolations()).toEqual([]);
});

test("an archive with a password is refused, and the owner reads why", async ({ openSession }) => {
  const admin = await adminSession(openSession, "owner-files-encrypted-admin");
  const owner = await ownerSession(openSession, "owner-files-encrypted");
  const id = await readyServer(admin, "parity-files-encrypted");
  servers.push(id);
  await put(await writeToken(owner, id), {
    "secret.7z": readFileSync(`${ARCHIVES}7z/encrypted.7z`),
    "secret.rar": readFileSync(`${ARCHIVES}rar/rar5-encrypted.rar`),
  });
  await owner.page.goto(routes.files(id));
  for (const archive of ["secret.7z", "secret.rar"]) {
    const row = await extractInTheBrowser(owner, archive, `from-${archive}`);
    await expect(row).toHaveAttribute("data-state", "failed", { timeout: 60_000 });
    // "Damaged" or "the node may not support it" sends the owner the wrong way.
    await expect.soft(row, archive).toContainText(/password|encrypted/i);
    await expect.soft(row, archive).not.toContainText("may not support");
  }
  // Nothing of them was written.
  const names = await entryNames(await readToken(owner, id), ".");
  expect(names).toEqual(expect.arrayContaining(["secret.7z", "secret.rar"]));
  for (const name of ["from-secret.7z", "from-secret.rar"]) {
    if (names.includes(name)) {
      expect(await entryNames(await readToken(owner, id), name), name).toEqual([]);
    }
  }
});

// The daemon is a release build: a halvo_e2e one may have a test origin that
// it reaches without a permission.
//
// AC: SPEC-0014 AC-15
test("a download from the local network needs the administrator's permission", async ({
  openSession,
}) => {
  test.setTimeout(8 * 60_000);
  expect(await daemonBuildTags(), "the build tags of the daemon").toEqual([]);
  const admin = await adminSession(openSession, "owner-files-pull-admin");
  const owner = await ownerSession(openSession, "owner-files-pull");
  const id = await readyServer(admin, "parity-files-pull");
  servers.push(id);
  const token = await writeToken(owner, id);
  const before = await nodeSettings(admin);

  let attempt = 0;
  /** One download in the foreground: its outcome and the name it would have. */
  const pull = async (target: string) => {
    const name = `pulled-${++attempt}.txt`;
    const res = await post(token, "/pulls", {
      url: target,
      directory: ".",
      filename: name,
      use_header_name: false,
      foreground: true,
    });
    if (res.status !== 202) return { name, outcome: (await problem(res)).code };
    const op = (await res.json()) as FileOperation;
    return { name, outcome: op.error_type ?? op.state };
  };
  const outcome = async (target: string) => (await pull(target)).outcome;
  const reaches = (want: string, message: string, target = originURL("/server-pack.txt")) =>
    expect
      .poll(() => outcome(target), {
        message,
        timeout: 30_000,
        intervals: [250, 500, 1000],
      })
      .toBe(want);

  const secure = tlsOriginURL("/server-pack.txt");
  const allowed = [{ host: ORIGIN.network, ports: [ORIGIN.port, ORIGIN.tlsPort] }];

  await startPrivateOrigin();
  try {
    expect(await outcome(originURL("/server-pack.txt")), "before").toBe("pull_target_forbidden");

    await changeNode(admin, {
      pull_plain_http: "private",
      pull_private_allowlist: allowed,
      pull_max_redirects: 2,
    });
    await reaches("succeeded", "the permission reaches the node");

    await test.step("the file arrives whole", async () => {
      const { name, outcome: state } = await pull(originURL("/server-pack.txt"));
      expect(state).toBe("succeeded");
      expect((await readContent(await readToken(owner, id), name)).toString()).toBe(ORIGIN.body);
    });

    await test.step("two redirects are followed, a third is not", async () => {
      expect(await outcome(redirectURL(2))).toBe("succeeded");
      const third = await pull(redirectURL(3));
      expect(third.outcome).not.toBe("succeeded");
      expect(await entryNames(await readToken(owner, id), ".")).not.toContain(third.name);
    });

    await test.step("another port and the node's own address stay closed", async () => {
      expect(await outcome(`http://${ORIGIN.host}:${ORIGIN.port + 1}/`)).toBe(
        "pull_target_forbidden",
      );
      // Inside the allowed network, but it is the node itself (S-15).
      expect(await outcome(`http://${ORIGIN.node}:${ORIGIN.port}/server-pack.txt`)).toBe(
        "pull_target_forbidden",
      );
    });

    await test.step("https, once the node trusts the certificate of the origin", async () => {
      const certificate = await serveTLS();
      // Allowed or not: an https address that proves nothing is no target.
      await reaches("pull_target_forbidden", "the origin answers, unknown to the node", secure);
      await restartDaemon(admin, { trust: certificate });
      await reaches("succeeded", "the daemon is back with its settings", secure);
      const { name, outcome: state } = await pull(secure);
      expect(state).toBe("succeeded");
      expect((await readContent(await readToken(owner, id), name)).toString()).toBe(ORIGIN.body);
    });

    await test.step("without the permission neither http nor https is left", async () => {
      await changeNode(admin, { pull_private_allowlist: [] });
      await reaches("pull_target_forbidden", "the withdrawal reaches the node");
      expect(await outcome(secure)).toBe("pull_target_forbidden");
    });

    await test.step("given again, both are back: only the permission was missing", async () => {
      await changeNode(admin, { pull_private_allowlist: allowed });
      await reaches("succeeded", "the permission is back");
      expect(await outcome(secure)).toBe("succeeded");
    });
  } finally {
    await changeNode(admin, {
      pull_plain_http: before.pull_plain_http ?? "off",
      pull_private_allowlist: before.pull_private_allowlist ?? [],
      pull_max_redirects: before.pull_max_redirects ?? 5,
    });
    await restartDaemon(admin);
    await stopPrivateOrigin();
  }
});
