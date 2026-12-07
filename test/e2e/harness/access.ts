// SPEC-0005 AC-39, D56: which browser sessions are scanned for hidden
// variable values before their recordings are redacted.
//
// Every session declares its access when it is opened; there is no default.
// `nonPrivileged` (owners, subusers, plain users) is scanned: its trace
// chunks and HAR must not contain a hidden value. `privileged` (the root
// admin) is exempt by design (`getAdminServer` returns hidden values) and is
// only redacted. `login()` refuses an admin login in a non-privileged session
// and a non-admin login in a privileged one, so an exemption can only cover
// admin traffic; `access.test.ts` requires the option on every `openSession`
// call of the specs.

export type SessionAccess = "privileged" | "nonPrivileged";

export interface SessionOptions {
  access: SessionAccess;
}

const ACCESS: readonly SessionAccess[] = ["privileged", "nonPrivileged"];

/** The declared access, or an error for a missing or unknown one (no default). */
export function sessionAccess(name: string, options: unknown): SessionAccess {
  const access = (options as { access?: unknown } | undefined)?.access;
  if (typeof access !== "string" || !ACCESS.includes(access as SessionAccess)) {
    throw new Error(
      `session ${name}: openSession needs { access: "privileged" | "nonPrivileged" } (AC-39)`,
    );
  }
  return access as SessionAccess;
}

/** Whether the session's recordings are scanned for hidden values before redaction. */
export const scansHiddenValues = (access: SessionAccess): boolean => access === "nonPrivileged";

/** Why `account` may not log in to a session of `access`, or null when it may. */
export function loginRefusal(
  session: string,
  access: SessionAccess,
  account: string,
  admin: string,
): string | null {
  const isAdmin = account === admin;
  if (isAdmin && access !== "privileged") {
    return `session ${session}: the admin logs in only to a privileged session`;
  }
  if (!isAdmin && access === "privileged") {
    return `session ${session}: ${account} is not the admin; its session must be nonPrivileged so it is scanned (AC-39)`;
  }
  return null;
}

/**
 * The `openSession(...)` calls in a spec's source that do not pass an
 * `access` option, as "line: call" strings. A call's argument list ends at
 * its balanced closing parenthesis.
 */
export function undeclaredSessions(source: string): string[] {
  const out: string[] = [];
  const re = /\bopenSession\(/g;
  for (let m = re.exec(source); m !== null; m = re.exec(source)) {
    let depth = 1;
    let i = m.index + m[0].length;
    for (; i < source.length && depth > 0; i++) {
      if (source[i] === "(") depth++;
      else if (source[i] === ")") depth--;
    }
    const args = source.slice(m.index + m[0].length, i - 1);
    if (/\baccess:\s*"(privileged|nonPrivileged)"/.test(args)) {
      continue;
    }
    const line = source.slice(0, m.index).split("\n").length;
    out.push(`${line}: openSession(${args.replace(/\s+/g, " ").trim()})`);
  }
  return out;
}
