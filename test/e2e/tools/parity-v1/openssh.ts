// TASK-0609: the sftp program of OpenSSH, as a server owner uses it, with an
// SSH key of the account. tools/sftpclient covers the other SFTP checks; it
// has no command for symbolic links.

import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { registerSecret } from "../../harness/run-state.ts";
import type { SftpTarget } from "../../harness/sftp.ts";
import { sshFingerprint } from "../../harness/sshkey.ts";

interface Outcome {
  code: number;
  stdout: string;
  stderr: string;
}

function program(name: string, args: readonly string[], stdin = ""): Promise<Outcome> {
  return new Promise((resolve, reject) => {
    const child = execFile(name, args, { timeout: 60_000 }, (err, stdout, stderr) => {
      if (err !== null && typeof err.code !== "number") {
        reject(new Error(`${name} did not run: ${err.message}`));
        return;
      }
      resolve({
        code: err === null ? 0 : (err.code as unknown as number),
        stdout,
        stderr,
      });
    });
    child.stdin?.end(stdin);
  });
}

export class OpenSSH {
  /** The public key to add to the account. */
  readonly publicKey: string;
  readonly #dir: string;

  private constructor(dir: string) {
    this.#dir = dir;
    this.publicKey = readFileSync(join(dir, "key.pub"), "utf8").trim();
  }

  static async create(): Promise<OpenSSH> {
    const dir = mkdtempSync(join(tmpdir(), "halvo-openssh-"));
    const made = await program("ssh-keygen", [
      ...["-q", "-t", "ed25519", "-N", "", "-C", "e2e-owner-parity"],
      ...["-f", join(dir, "key")],
    ]);
    if (made.code !== 0) throw new Error(`ssh-keygen failed: ${made.stderr}`);
    registerSecret("ssh-private-key-openssh", readFileSync(join(dir, "key"), "utf8"));
    return new OpenSSH(dir);
  }

  /** Trusts the server's key only if it is the one the panel shows. */
  async trust(target: SftpTarget): Promise<void> {
    const scan = await program("ssh-keyscan", ["-p", String(target.port), target.host]);
    const lines = scan.stdout.split("\n").filter((line) => {
      const blob = line.split(" ")[2];
      return (
        blob !== undefined && sshFingerprint(Buffer.from(blob, "base64")) === target.fingerprint
      );
    });
    if (lines.length === 0) throw new Error("no host key has the fingerprint the panel shows");
    writeFileSync(join(this.#dir, "known_hosts"), `${lines.join("\n")}\n`, {
      mode: 0o600,
    });
  }

  /** Runs `commands` in one session; it ends at the first one that fails. */
  batch(target: SftpTarget, commands: readonly string[]): Promise<Outcome> {
    return program(
      "sftp",
      [
        ...["-F", "none", "-b", "-", "-P", String(target.port), "-i", join(this.#dir, "key")],
        ...["-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none"],
        ...["-o", "PreferredAuthentications=publickey", "-o", "StrictHostKeyChecking=yes"],
        ...["-o", `UserKnownHostsFile=${join(this.#dir, "known_hosts")}`],
        ...["-o", "GlobalKnownHostsFile=/dev/null"],
        `${target.username}@${target.host}`,
      ],
      `${commands.join("\n")}\n`,
    );
  }

  close(): void {
    rmSync(this.#dir, { recursive: true, force: true });
  }
}
