// TASK-0286 (P-01): every catalog event as one line of plain language: who
// did what to which object ("admin started Lobby"). The messages use three
// placeholders that the timeline fills with React nodes or text:
//   {actor}  who caused the event (bold),
//   {object} the event's main subject ("backup Wochenend-Sicherung"),
//   {detail} one short plain value from the event's properties.
// Events this build does not know, or without a sentence here, fall back to
// the catalog description. Raw keys and values stay in the detail view.

import type { ActivityName } from "@halvo/api-client/activity";
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";

// Placeholder names for the message macro; the timeline passes the real values.
const actor = "";
const object = "";
const detail = "";

type Props = Record<string, unknown>;

/** A sentence, or a choice between sentences by the event's properties. */
type Sentence = MessageDescriptor | ((properties: Props) => MessageDescriptor);

const failed = (properties: Props) => properties.succeeded === false;

// Names of outside services as they write them; the panel's own integrations
// have a sentence of their own.
const serviceNames: Record<string, string> = {
  turnstile: "Cloudflare Turnstile",
  recaptcha: "Google reCAPTCHA",
  gravatar: "Gravatar",
  uiavatars: "UI Avatars",
};

const sentences: Partial<Record<ActivityName, Sentence>> = {
  // Account
  "account:api-key.create": msg`${actor} created ${object}`,
  "account:api-key.delete": msg`${actor} deleted ${object}`,
  "account:avatar.delete": msg`${actor} removed the profile picture`,
  "account:avatar.update": msg`${actor} uploaded a profile picture`,
  "account:data.export": msg`${actor} exported the account data`,
  "account:delete": msg`${actor} deleted the account`,
  "account:email.change": msg`${actor} changed the email address`,
  "account:email.change-request": msg`${actor} requested a new email address`,
  "account:identity.link": msg`${actor} linked an external account`,
  "account:identity.unlink": msg`${actor} unlinked an external account`,
  "account:mfa.disable": msg`${actor} turned off a second factor`,
  "account:mfa.enable": msg`${actor} set up a second factor`,
  "account:passkey.add": msg`${actor} added the passkey ${detail}`,
  "account:passkey.remove": msg`${actor} removed the passkey ${detail}`,
  "account:passkey.rename": msg`${actor} renamed the passkey ${detail}`,
  "account:passkey.suspect": msg`The passkey ${detail} was marked as suspicious (possible clone)`,
  "account:password.change": msg`${actor} changed the password`,
  "account:password.reset": msg`${actor} reset the password`,
  "account:password.reset-request": msg`${actor} requested a password reset`,
  "account:profile.update": msg`${actor} changed the profile`,
  "account:recovery-codes.regenerate": msg`${actor} created new recovery codes`,
  "account:session.revoke": msg`${actor} ended sessions`,
  "account:setup": msg`${actor} set up the account`,
  "account:sftp.update": msg`${actor} changed the SFTP sign-in`,
  "account:ssh-key.create": msg`${actor} added the SSH key ${detail}`,
  "account:ssh-key.delete": msg`${actor} removed the SSH key ${detail}`,
  "account:username.change": msg`${actor} changed the username`,

  // Sign-in
  "auth:api-key.ip-denied": msg`${object} was refused by its IP allowlist`,
  "auth:login": msg`${actor} signed in`,
  "auth:login.failed": msg`Sign-in as ${object} failed`,
  "auth:logout": msg`${actor} signed out`,
  "auth:mfa.failure": msg`${actor} entered a wrong second factor`,
  "auth:mfa.success": msg`${actor} confirmed the second factor`,
  "auth:recovery-code.use": msg`${actor} used a recovery code`,
  "auth:recovery.redeem": msg`${actor} redeemed a recovery ticket`,
  "auth:sudo": msg`${actor} confirmed their identity for a protected action`,

  // Server
  "server:allocation.create": msg`${actor} added port ${detail}`,
  "server:allocation.delete": msg`${actor} removed port ${detail}`,
  "server:allocation.primary": msg`${actor} made port ${detail} the primary port`,
  "server:allocation.update": msg`${actor} changed port ${detail}`,
  "server:backup.complete": msg`${object} completed`,
  "server:backup.delete": msg`${actor} deleted ${object}`,
  "server:backup.download": msg`${actor} downloaded ${object}`,
  "server:backup.fail": msg`${object} failed`,
  "server:backup.lock": msg`${actor} locked ${object}`,
  "server:backup.rename": msg`${actor} renamed ${object}`,
  "server:backup.restore": msg`${actor} started restoring ${object}`,
  "server:backup.restore-complete": msg`${object} was restored`,
  "server:backup.restore-fail": msg`Restoring ${object} failed`,
  "server:backup.start": msg`${actor} started ${object}`,
  "server:backup.unlock": msg`${actor} unlocked ${object}`,
  "server:console.command": msg`${actor} sent a console command`,
  "server:crashed": msg`${object} crashed`,
  "server:database.create": msg`${actor} created ${object}`,
  "server:database.delete": msg`${actor} deleted ${object}`,
  "server:database.rotate-password": msg`${actor} renewed the password of ${object}`,
  "server:database.view-password": (properties) =>
    typeof properties.count === "number" && properties.count > 1
      ? msg`${actor} viewed the passwords of ${detail} databases`
      : msg`${actor} viewed the password of ${object}`,
  "server:file.chmod": msg`${actor} changed the permissions of ${object}`,
  "server:file.compress": msg`${actor} archived ${object}`,
  "server:file.copy": msg`${actor} copied ${detail}`,
  "server:file.create-directory": msg`${actor} created a folder: ${object}`,
  "server:file.decompress": msg`${actor} unpacked ${object}`,
  "server:file.delete": msg`${actor} deleted ${object}`,
  "server:file.download": msg`${actor} downloaded ${object}`,
  "server:file.pull": msg`${actor} fetched a file from ${detail}`,
  "server:file.rename": msg`${actor} moved ${object}`,
  "server:file.write": msg`${actor} saved ${object}`,
  "server:install.finish": (properties) =>
    failed(properties) ? msg`Installing ${object} failed` : msg`${object} was installed`,
  "server:mount.toggle": (properties) =>
    properties.enabled === false
      ? msg`${actor} turned off ${object}`
      : msg`${actor} turned on ${object}`,
  "server:power.kill": msg`${actor} force-stopped ${object}`,
  "server:power.restart": msg`${actor} restarted ${object}`,
  "server:power.start": msg`${actor} started ${object}`,
  "server:power.stop": msg`${actor} stopped ${object}`,
  "server:reinstall": msg`${actor} started reinstalling ${object}`,
  "server:reinstall.finish": (properties) =>
    failed(properties) ? msg`Reinstalling ${object} failed` : msg`${object} was reinstalled`,
  "server:schedule.create": msg`${actor} created ${object}`,
  "server:schedule.delete": msg`${actor} deleted ${object}`,
  "server:schedule.execute": msg`${actor} ran ${object} now`,
  "server:schedule.paused": msg`${object} was paused`,
  "server:schedule.run": (properties) =>
    typeof properties.failed_steps === "number" && properties.failed_steps > 0
      ? msg`${object} ran with errors`
      : msg`${object} ran`,
  "server:schedule.update": msg`${actor} changed ${object}`,
  "server:settings.description": msg`${actor} changed the description of ${object}`,
  "server:settings.icon-delete": msg`${actor} removed the icon of ${object}`,
  "server:settings.icon-update": msg`${actor} changed the icon of ${object}`,
  "server:settings.rename": msg`${actor} renamed the server to ${object}`,
  "server:sftp.create": msg`${actor} created ${object} over SFTP`,
  "server:sftp.delete": msg`${actor} deleted ${object} over SFTP`,
  "server:sftp.rename": msg`${actor} renamed ${object} over SFTP`,
  "server:sftp.write": msg`${actor} uploaded ${object} over SFTP`,
  "server:startup.edit": msg`${actor} changed the startup variable ${detail}`,
  "server:startup.image": msg`${actor} changed the container image of ${object}`,
  "server:subuser.create": msg`${actor} invited ${object}`,
  "server:subuser.delete": msg`${actor} removed ${object}`,
  "server:subuser.update": msg`${actor} changed the permissions of ${object}`,
  "server:task.create": msg`${actor} added a task to ${object}`,
  "server:task.delete": msg`${actor} removed a task from ${object}`,
  "server:task.update": msg`${actor} changed a task of ${object}`,
  "server:webhook.create": msg`${actor} created ${object}`,
  "server:webhook.delete": msg`${actor} deleted ${object}`,
  "server:webhook.redeliver": msg`${actor} redelivered ${object}`,
  "server:webhook.rotate-secret": msg`${actor} renewed the secret of ${object}`,
  "server:webhook.update": msg`${actor} changed ${object}`,

  // Nodes
  "node:maintenance.cleanup": msg`${actor} cleaned up`,
  "node:maintenance.image-prune": msg`${actor} removed unused images`,
  "node:runtime_vulnerable": msg`The security advisories of the container runtime on ${object} changed`,

  // Admin
  "admin:allocation.create": msg`${actor} added ports on ${object}`,
  "admin:allocation.delete": msg`${actor} removed ports on ${object}`,
  "admin:allocation.ip-change": msg`${actor} changed the IP of ports on ${object}`,
  "admin:allocation.update": msg`${actor} changed ports on ${object}`,
  "admin:api-key.create": msg`${actor} created ${object}`,
  "admin:api-key.delete": msg`${actor} deleted ${object}`,
  "admin:backup-repository.move": msg`${actor} moved a backup repository to ${object}`,
  "admin:backup.delete": msg`${actor} deleted ${object}`,
  "admin:backup.force-fail": msg`${actor} marked ${object} as failed`,
  "admin:backup.review-suspicious": msg`${actor} reviewed the suspicious ${object}`,
  "admin:backup.unlock": msg`${actor} unlocked ${object}`,
  "admin:backup.update": msg`${actor} changed ${object}`,
  "admin:backup_target.create": msg`${actor} created ${object}`,
  "admin:backup_target.delete": msg`${actor} deleted ${object}`,
  "admin:backup_target.rotate-credential": msg`${actor} renewed the credentials of ${object}`,
  "admin:backup_target.update": msg`${actor} changed ${object}`,
  "admin:database.cleanup": msg`${actor} cleaned up an orphaned database on ${object}`,
  "admin:database.forget": msg`${actor} forgot a database on ${object}`,
  "admin:database_host.create": msg`${actor} created ${object}`,
  "admin:database_host.delete": msg`${actor} deleted ${object}`,
  "admin:database_host.update": msg`${actor} changed ${object}`,
  "admin:egg-index.source-add": msg`${actor} added ${object}`,
  "admin:egg-index.source-delete": msg`${actor} deleted ${object}`,
  "admin:egg.create": msg`${actor} created ${object}`,
  "admin:egg.delete": msg`${actor} deleted ${object}`,
  "admin:egg.duplicate": msg`${actor} duplicated ${object}`,
  "admin:egg.icon-delete": msg`${actor} removed the icon of ${object}`,
  "admin:egg.icon-update": msg`${actor} changed the icon of ${object}`,
  "admin:egg.import": msg`${actor} imported ${object}`,
  "admin:egg.refresh": msg`${actor} refreshed ${object}`,
  "admin:egg.update": msg`${actor} changed ${object}`,
  "admin:health.refresh": msg`${actor} refreshed the health checks`,
  "admin:health.token-rotate": msg`${actor} renewed the status token`,
  "admin:identity-provider.create": msg`${actor} created ${object}`,
  "admin:identity-provider.delete": msg`${actor} deleted ${object}`,
  "admin:identity-provider.update": msg`${actor} changed ${object}`,
  "admin:integration.disable": (properties) => {
    if (properties.integration === "telemetry") return msg`${actor} turned off telemetry`;
    if (properties.integration === "paste")
      return msg`${actor} turned off uploads to the paste service`;
    return msg`${actor} turned off the external service ${detail}`;
  },
  "admin:integration.enable": (properties) => {
    if (properties.integration === "telemetry") return msg`${actor} turned on telemetry`;
    if (properties.integration === "paste")
      return msg`${actor} turned on uploads to the paste service`;
    return msg`${actor} turned on the external service ${detail}`;
  },
  "admin:logs.delete": msg`${actor} deleted the panel log of ${detail}`,
  "admin:logs.upload": msg`${actor} uploaded the panel log of ${detail} to the paste service`,
  "admin:maintenance.cleanup": msg`${actor} ran the maintenance cleanup`,
  "admin:mount.create": msg`${actor} created ${object}`,
  "admin:mount.delete": msg`${actor} deleted ${object}`,
  "admin:mount.update": msg`${actor} changed ${object}`,
  "admin:node.backup-target": msg`${actor} changed the backup target of ${object}`,
  "admin:node.create": msg`${actor} created ${object}`,
  "admin:node.daemon_settings.update": msg`${actor} changed the daemon settings of ${object}`,
  "admin:node.decommission": msg`${actor} decommissioned ${object}`,
  "admin:node.delete": msg`${actor} deleted ${object}`,
  "admin:node.diagnostics-create": msg`${actor} requested diagnostics of ${object}`,
  "admin:node.diagnostics-download": msg`${actor} downloaded the diagnostics of ${object}`,
  "admin:node.diagnostics-upload": msg`${actor} uploaded the diagnostics of ${object} to the paste service`,
  "admin:node.enroll": msg`${object} was enrolled`,
  "admin:node.image_prune": (properties) =>
    properties.dry_run === true
      ? msg`${actor} checked ${object} for unused images`
      : msg`${actor} removed unused images on ${object}`,
  "admin:node.power": msg`${actor} started a power action for the servers on ${object}`,
  "admin:node.update": msg`${actor} changed ${object}`,
  "admin:public-url.change": msg`${actor} changed the public panel URL`,
  "admin:recovery.init": msg`${actor} set up the backup recovery words`,
  "admin:recovery.rotate": msg`${actor} renewed the backup recovery words`,
  "admin:role.create": msg`${actor} created ${object}`,
  "admin:role.delete": msg`${actor} deleted ${object}`,
  "admin:role.update": msg`${actor} changed ${object}`,
  "admin:server.allocations": msg`${actor} changed the ports of ${object}`,
  "admin:server.create": msg`${actor} created ${object}`,
  "admin:server.delete": msg`${actor} deleted ${object}`,
  "admin:server.details": msg`${actor} changed the details of ${object}`,
  "admin:server.feature-limits": msg`${actor} changed the feature limits of ${object}`,
  "admin:server.install-state": msg`${actor} overrode the install state of ${object}`,
  "admin:server.mounts": msg`${actor} changed the mounts of ${object}`,
  "admin:server.resources": msg`${actor} changed the resources of ${object}`,
  "admin:server.startup": msg`${actor} changed the startup of ${object}`,
  "admin:server.suspend": msg`${actor} suspended ${object}`,
  "admin:server.transfer-cancel": msg`${actor} cancelled the transfer of ${object}`,
  "admin:server.transfer-complete": msg`The transfer of ${object} completed`,
  "admin:server.transfer-fail": msg`The transfer of ${object} failed`,
  "admin:server.transfer-revert": msg`The transfer of ${object} was reverted`,
  "admin:server.transfer-start": msg`${actor} started the transfer of ${object}`,
  "admin:server.unsuspend": msg`${actor} unsuspended ${object}`,
  "admin:settings.update": msg`${actor} changed the panel settings`,
  "admin:setup.complete": msg`${actor} completed the setup`,
  "admin:telemetry.send": (properties) =>
    properties.status === "failed" ? msg`Sending telemetry failed` : msg`Telemetry was sent`,
  "admin:update.node-start": msg`${actor} started the update of ${object}`,
  "admin:update.start": msg`${actor} started the panel update`,
  "admin:user.api-key-delete": msg`${actor} revoked an API key of ${object}`,
  "admin:user.api-keys-read": msg`${actor} viewed the API keys of ${object}`,
  "admin:user.avatar-delete": msg`${actor} removed the profile picture of ${object}`,
  "admin:user.create": msg`${actor} created the user ${object}`,
  "admin:user.data-export": msg`${actor} exported the account data of ${object}`,
  "admin:user.delete": msg`${actor} deleted the user ${object}`,
  "admin:user.identity-unlink": msg`${actor} unlinked an external account of ${object}`,
  "admin:user.mfa-disabled": msg`The second factors of ${object} were removed on the command line`,
  "admin:user.mfa-reset": msg`${actor} reset the second factors of ${object}`,
  "admin:user.password-reset-send": msg`${actor} sent a password reset mail to ${object}`,
  "admin:user.password-set": msg`${actor} set the password of ${object}`,
  "admin:user.preferences-update": msg`${actor} changed the preferences of ${object}`,
  "admin:user.recovered": msg`A recovery ticket for ${object} was issued on the command line`,
  "admin:user.role-assign": msg`${actor} assigned a role to ${object}`,
  "admin:user.role-remove": msg`${actor} removed a role from ${object}`,
  "admin:user.root-grant": msg`${actor} made ${object} a root admin`,
  "admin:user.root-revoke": msg`${actor} removed root admin from ${object}`,
  "admin:user.servers-suspension": msg`${actor} changed the suspension of the servers of ${object}`,
  "admin:user.setup-resend": msg`${actor} resent the setup mail to ${object}`,
  "admin:user.ssh-key-delete": msg`${actor} deleted an SSH key of ${object}`,
  "admin:user.ssh-keys-read": msg`${actor} viewed the SSH keys of ${object}`,
  "admin:user.suspend": msg`${actor} suspended the user ${object}`,
  "admin:user.unsuspend": msg`${actor} unsuspended the user ${object}`,
  "admin:user.update": msg`${actor} changed the user ${object}`,
  "admin:webhook.create": msg`${actor} created ${object}`,
  "admin:webhook.delete": msg`${actor} deleted ${object}`,
  "admin:webhook.redeliver": msg`${actor} redelivered ${object}`,
  "admin:webhook.rotate-secret": msg`${actor} renewed the secret of ${object}`,
  "admin:webhook.update": msg`${actor} changed ${object}`,
  "halvo:webhook.test": msg`${actor} sent a test webhook`,
};

/** The sentence of an event, or undefined for an event without one. */
export function activitySentence(name: string, properties: Props): MessageDescriptor | undefined {
  if (!Object.hasOwn(sentences, name)) return undefined;
  const sentence = sentences[name as ActivityName];
  if (sentence === undefined) return undefined;
  return typeof sentence === "function" ? sentence(properties) : sentence;
}

/** The value for `{detail}`: one short plain value from the properties. */
export function activityDetail(name: string, properties: Props): string | undefined {
  const text = (key: string) => {
    const value = properties[key];
    return typeof value === "string" && value !== "" ? value : undefined;
  };
  switch (name) {
    case "server:allocation.create":
    case "server:allocation.delete":
    case "server:allocation.primary":
    case "server:allocation.update": {
      const ip = text("ip");
      const port = properties.port;
      if (ip === undefined || typeof port !== "number") return undefined;
      return ip.includes(":") ? `[${ip}]:${port}` : `${ip}:${port}`;
    }
    case "account:passkey.add":
    case "account:passkey.remove":
    case "account:passkey.suspect":
    case "account:ssh-key.create":
    case "account:ssh-key.delete":
      return text("name");
    case "account:passkey.rename":
      return text("new_name");
    case "server:database.view-password":
      return typeof properties.count === "number" ? String(properties.count) : undefined;
    case "server:file.copy":
      return text("source");
    case "server:file.pull":
      return text("host");
    case "server:startup.edit":
      return text("variable");
    case "admin:logs.delete":
    case "admin:logs.upload":
      return text("date");
    case "admin:integration.disable":
    case "admin:integration.enable": {
      const service = text("integration");
      return service === undefined ? undefined : (serviceNames[service] ?? service);
    }
    default:
      return undefined;
  }
}

/**
 * A short note after the sentence in plain words (why it failed, how it was
 * started, the former name), or undefined. Unknown values are left to the
 * detail view rather than shown raw.
 */
export function activityNote(i18n: I18n, name: string, properties: Props): string | undefined {
  const value = (key: string) => properties[key];
  const notes: string[] = [];
  const add = (descriptor: MessageDescriptor | undefined) => {
    if (descriptor !== undefined) notes.push(i18n._(descriptor));
  };
  if (name.startsWith("server:power.") || name === "server:console.command") {
    if (value("source") === "schedule") add(msg`by a schedule`);
  }
  if (name === "server:crashed") {
    add(
      {
        exited: msg`the process exited`,
        oom_killed: msg`out of memory`,
        killed: msg`the process was killed`,
        runtime_error: msg`runtime error`,
      }[String(value("exit_reason"))],
    );
    add(
      {
        restarted: msg`restarted automatically`,
        crash_locked: msg`crash lock on`,
        policy_disabled: msg`no automatic restart`,
      }[String(value("restart_decision"))],
    );
  }
  if (name === "auth:login.failed" && value("reason") === "invalid_credentials") {
    add(msg`wrong credentials`);
  }
  if (name === "auth:mfa.failure" || name === "auth:mfa.success") {
    add(
      {
        totp: msg`authenticator app`,
        recovery_code: msg`recovery code`,
        email: msg`email code`,
        passkey: msg`passkey`,
      }[String(value("kind"))],
    );
  }
  if (name === "account:mfa.enable" || name === "account:mfa.disable") {
    add({ totp: msg`authenticator app`, email: msg`email code` }[String(value("kind"))]);
  }
  if (name === "auth:login" || name === "auth:sudo") {
    add(
      {
        password: msg`with password`,
        passkey: msg`with passkey`,
        totp: msg`with authenticator app`,
        recovery_code: msg`with recovery code`,
        email: msg`with email code`,
        oidc: msg`with OIDC`,
        discord: msg`with Discord`,
        github: msg`with GitHub`,
        steam: msg`with Steam`,
      }[String(value("method"))],
    );
  }
  if (name === "account:identity.link" || name === "account:identity.unlink") {
    const kind = value("kind");
    const providers: Record<string, string> = {
      oidc: "OIDC",
      discord: "Discord",
      github: "GitHub",
      steam: "Steam",
    };
    if (typeof kind === "string" && Object.hasOwn(providers, kind)) {
      notes.push(providers[kind] ?? kind);
    }
  }
  if (name === "server:backup.complete" && value("incomplete") === true) add(msg`incomplete`);
  if (name === "server:backup.start" && value("scheduled") === true) add(msg`by a schedule`);
  const formerName = value("old_name");
  if (
    (name === "server:settings.rename" ||
      name === "account:username.change" ||
      name === "server:backup.rename") &&
    typeof formerName === "string" &&
    formerName !== ""
  ) {
    notes.push(i18n._(msg`formerly ${formerName}`));
  }
  const count = value("count");
  if (name === "account:session.revoke" && typeof count === "number") {
    add(msg`${plural(count, { one: "# session", other: "# sessions" })}`);
  }
  return notes.length > 0 ? notes.join(" · ") : undefined;
}
