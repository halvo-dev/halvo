import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { CheckCircle2Icon, LoaderCircleIcon } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { CopyButton } from "@/components/ui/copy-button";
import { installCommand, publicHost } from "@/features/nodes/install-command";
import { isEnrollmentConnected, nodeEnrollmentQueryOptions } from "@/features/nodes/node-queries";
import { updatesQueryOptions } from "@/features/updates/update-queries";
import type { Enrollment, Node } from "@/lib/api";
import { selectContents } from "@/lib/copy";
import { headingFocusClass } from "@/lib/focus";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/**
 * Shows the enrollment command exactly once (SPEC-0001 § Behavior 3) and waits
 * for the daemon to connect. For a new server it also shows the one-command
 * install line with --public-host from the node's public URL (SPEC-0012 D52)
 * and, separately, the token its prompt asks for (the line itself carries
 * none, audit J-11); the `halvod enroll` line stays for a server that has
 * halvod already. While the panel serves its self-signed certificate both
 * commands pin it and the panel shows the fingerprint (TASK-0186, J-02). The
 * enrollment lives only in the parent's state; closing the panel drops it. It
 * is never logged and never enters the query cache. With `local` (the setup
 * wizard's node step, D20(8)) the install line ends in --local; without
 * `onClose` there is no close button; `onConnected` hears the connection.
 * `bare` (TASK-0280, the nodes page's dialog) drops the card and its heading:
 * the dialog's title names the node and takes the focus.
 */
export function EnrollmentPanel({
  node,
  enrollment,
  local = false,
  onClose,
  onConnected,
  bare = false,
}: {
  node: Node;
  enrollment: Enrollment;
  local?: boolean;
  onClose?: () => void;
  onConnected?: () => void;
  bare?: boolean;
}) {
  const { t, i18n } = useLingui();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  // Captured once: "connected" means a new enrollment, not an earlier one.
  const [enrolledAtBefore] = useState(node.enrolled_at);
  const live = useQuery(nodeEnrollmentQueryOptions(node.id, enrolledAtBefore));
  const connected = live.data !== undefined && isEnrollmentConnected(live.data, enrolledAtBefore);
  const user = useCurrentUser();
  const mayReadUpdates = canPerform(user, "admin.updates.read");
  const overview = useQuery({ ...updatesQueryOptions, enabled: mayReadUpdates });

  useEffect(() => {
    if (!bare) headingRef.current?.focus();
  }, [bare]);

  const connectedRef = useRef(onConnected);
  connectedRef.current = onConnected;
  useEffect(() => {
    if (connected) connectedRef.current?.();
  }, [connected]);

  const expires = formatDateTime(enrollment.expires_at, i18n.locale);
  const name = node.name;
  const install =
    mayReadUpdates && overview.isSuccess
      ? installCommand(enrollment, node.public_url, overview.data, { local })
      : null;
  const certHost = publicHost(node.public_url);
  const fingerprint = enrollment.panel_fingerprint;

  const intro = (
    <>
      {install !== null ? (
        <Trans>
          Run one of these commands on the node. They are shown only once: copy the one you need
          now. They expire at {expires}.
        </Trans>
      ) : (
        <Trans>
          Run this command on the node. It is shown only once: copy it now. It expires at {expires}.
        </Trans>
      )}
    </>
  );
  const body = (
    <>
      {fingerprint !== undefined && (
        <section aria-labelledby={`${headingId}-pin`} className="flex min-w-0 flex-col gap-2">
          <h3 id={`${headingId}-pin`} className="text-sm font-semibold">
            <Trans>Panel certificate</Trans>
          </h3>
          <p className="text-sm text-muted-foreground">
            <Trans>
              This panel uses a self-signed certificate. The commands pin its SHA-256 fingerprint
              with --fingerprint, so the node trusts only this certificate:
            </Trans>
          </p>
          <p
            data-testid="panel-fingerprint"
            className="max-w-full rounded-lg border bg-muted p-3 font-mono text-sm break-all"
          >
            {fingerprint}
          </p>
        </section>
      )}
      {install !== null && (
        <CommandBlock
          title={t`New server`}
          hint={
            local
              ? t`Run it in a terminal on this server, the one the panel runs on. It installs Docker and halvod and enrolls the node. The command contains no token: the script asks for the enrollment token below, so it never appears in the process list. The node's data-path certificate names ${certHost}, the host of its public URL. --local skips the check that the panel is reachable through its public address, which this server does not need.`
              : t`Installs Docker and halvod on a new server and enrolls it. The command contains no token: the script asks for the enrollment token below, so it never appears in the process list. The node's data-path certificate names ${certHost}, the host of its public URL. On the panel's own server, add --local at the end.`
          }
          command={install}
          copyLabel={t`Copy the install command`}
          first
          testId="install-command"
        />
      )}
      {install !== null && (
        <CommandBlock
          title={t`Enrollment token`}
          hint={t`Paste it when the install script asks for it. It is valid once, for one hour.`}
          command={enrollment.token}
          copyLabel={t`Copy the token`}
          testId="enrollment-token"
        />
      )}
      <CommandBlock
        title={install !== null ? t`If halvod is already installed` : undefined}
        command={enrollment.command}
        copyLabel={install !== null ? t`Copy the enroll command` : t`Copy command`}
        first={install === null}
        testId="enrollment-command"
      />
      <p
        role="status"
        data-connected={connected}
        className="flex items-center gap-2 text-sm font-medium"
      >
        {connected ? (
          <>
            <CheckCircle2Icon aria-hidden="true" className="size-4 text-success" />
            <Trans>Connected</Trans>
          </>
        ) : (
          <>
            <LoaderCircleIcon aria-hidden="true" className="size-4 motion-safe:animate-spin" />
            <Trans>Waiting for the node to connect…</Trans>
          </>
        )}
      </p>
      {onClose !== undefined && (
        <div>
          <Button variant="outline" onClick={onClose}>
            {connected ? <Trans>Done</Trans> : <Trans>Close</Trans>}
          </Button>
        </div>
      )}
    </>
  );

  if (bare) {
    return (
      <div className="flex min-w-0 flex-col gap-4" data-enrollment={node.id}>
        <p className="text-sm break-words text-muted-foreground">{intro}</p>
        {body}
      </div>
    );
  }

  return (
    <Card aria-labelledby={headingId} role="region" className="border-primary/40">
      <CardHeader>
        <CardTitle>
          <h2
            id={headingId}
            ref={headingRef}
            tabIndex={-1}
            className={cn("text-lg font-semibold break-words", headingFocusClass)}
          >
            <Trans>Enroll {name}</Trans>
          </h2>
        </CardTitle>
        <CardDescription>{intro}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">{body}</CardContent>
    </Card>
  );
}

/** One command line with its copy button and copy status. */
export function CommandBlock({
  title,
  hint,
  command,
  copyLabel,
  testId,
  first,
  heading,
}: {
  title?: string | undefined;
  hint?: string | undefined;
  command: string;
  copyLabel: string;
  testId: string;
  /** The step to do first: the one primary button of the panel. */
  first?: boolean;
  /** The level of the title, one below the heading that the block belongs to. */
  heading?: "h2" | "h3";
}) {
  // No default in the parameters: the React Compiler skips such a function.
  const Heading = heading ?? "h3";
  const titleId = useId();
  const commandRef = useRef<HTMLPreElement>(null);

  return (
    <section
      aria-labelledby={title === undefined ? undefined : titleId}
      className="flex min-w-0 flex-col gap-2"
    >
      {title !== undefined && (
        <Heading id={titleId} className="text-sm font-semibold">
          {title}
        </Heading>
      )}
      {hint !== undefined && <p className="text-sm text-muted-foreground">{hint}</p>}
      <pre
        ref={commandRef}
        data-testid={testId}
        className="max-w-full overflow-x-auto rounded-lg border bg-muted p-3 font-mono text-sm break-all whitespace-pre-wrap"
      >
        <code>{command}</code>
      </pre>
      <div className="flex flex-wrap items-center gap-2">
        <CopyButton
          variant={first === true ? "default" : "outline"}
          value={command}
          onFailed={() => selectContents(commandRef.current)}
        >
          {copyLabel}
        </CopyButton>
      </div>
    </section>
  );
}
