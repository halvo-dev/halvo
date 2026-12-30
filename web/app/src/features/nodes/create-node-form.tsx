import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { isNodeName, isNodeUrl } from "@/features/nodes/node-identity-model";
import { type PanelUrls, SameHostWarning } from "@/features/nodes/same-host-warning";
import { ApiError, api, type Enrollment, isApiError, type Node, unwrap } from "@/lib/api";
import { problemMessage } from "@/lib/problem-messages";
import { sharesPanelHost } from "@/lib/same-host";

/** The port the daemon's data path listens on by default (SPEC-0004 § CLI). */
export const DEFAULT_NODE_PORT = 8443;

export interface CreatedNode {
  node: Node;
  enrollment: Enrollment;
}

/**
 * The node's public URL suggested for the panel's own server: `https://`, the
 * host the panel is reached at and the daemon's default port (audit J-05). An
 * address that does not parse gives an empty suggestion.
 */
export function suggestedNodeUrl(panelUrl: string): string {
  try {
    const host = new URL(panelUrl).hostname;
    return host === "" ? "" : `https://${host}:${DEFAULT_NODE_PORT}`;
  } catch {
    return "";
  }
}

/**
 * The form that creates a node (`POST /api/application/nodes`) and hands the
 * node with its one-time enrollment to `onCreated`. Used by the nodes page and
 * by the setup wizard's node step, which prefill name and URL. While the URL
 * uses the panel's host name, a non-blocking notice explains the shared
 * cookies (TASK-0328, T-D10); `local` (the setup wizard, node.sh --local)
 * says that this is expected for the panel's own server.
 */
export function CreateNodeForm({
  defaultName = "",
  defaultUrl = "",
  submitLabel,
  local = false,
  panelUrls,
  onCreated,
  onPendingChange,
  footer,
}: {
  defaultName?: string;
  defaultUrl?: string;
  submitLabel?: string;
  local?: boolean;
  /** The panel's addresses (`usePanelUrls`, or `panelUrlsFrom` in the setup wizard). */
  panelUrls: PanelUrls;
  onCreated: (value: CreatedNode) => void;
  /** Tells a dialog around the form to stay open while the request runs. */
  onPendingChange?: (pending: boolean) => void;
  /** Draws a dialog's action row around the submit button. */
  footer?: (submit: ReactNode) => ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const formRef = useRef<HTMLFormElement>(null);
  const nameRef = useRef<HTMLInputElement>(null);
  const urlRef = useRef<HTMLInputElement>(null);
  const [errors, setErrors] = useState<{ name?: string; public_url?: string }>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [url, setUrl] = useState(defaultUrl);
  const sameHost = sharesPanelHost(url, panelUrls);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const data = new FormData(event.currentTarget);
    const name = String(data.get("name") ?? "").trim();
    const publicUrl = String(data.get("public_url") ?? "").trim();
    const next: { name?: string; public_url?: string } = {};
    if (!isNodeName(name)) next.name = t`Enter a name with 1 to 64 characters.`;
    if (!isNodeUrl(publicUrl)) {
      next.public_url = t`Enter the node's address, for example https://node-1.example.com:8443.`;
    }
    setErrors(next);
    setFormError(undefined);
    if (next.name !== undefined) return nameRef.current?.focus();
    if (next.public_url !== undefined) return urlRef.current?.focus();

    setPending(true);
    onPendingChange?.(true);
    try {
      const created = await unwrap(
        api.POST("/api/application/nodes", { body: { name, public_url: publicUrl } }),
      );
      formRef.current?.reset();
      setUrl(defaultUrl);
      onCreated({ node: created.node, enrollment: created.enrollment });
    } catch (error) {
      if (isApiError(error, "conflict")) {
        setErrors({ name: t`A node with this name already exists.` });
        nameRef.current?.focus();
      } else if (isApiError(error, "validation_failed")) {
        const fieldErrors: { name?: string; public_url?: string } = {};
        for (const fieldError of error.fieldErrors) {
          if (fieldError.pointer === "/name")
            fieldErrors.name = t`Enter a name with 1 to 64 characters.`;
          if (fieldError.pointer === "/public_url") {
            fieldErrors.public_url = t`Enter an https address of at most 255 bytes (http only in development on this machine).`;
          }
        }
        setErrors(fieldErrors);
        if (fieldErrors.name !== undefined) nameRef.current?.focus();
        else if (fieldErrors.public_url !== undefined) urlRef.current?.focus();
        else setFormError(problemMessage(i18n, "validation_failed"));
      } else if (error instanceof ApiError && error.code !== undefined) {
        setFormError(problemMessage(i18n, error.code));
      } else {
        setFormError(t`The node could not be created. Check your connection and try again.`);
      }
    } finally {
      setPending(false);
      onPendingChange?.(false);
    }
  }

  const submit = (
    <Button type="submit" aria-busy={pending} aria-disabled={pending}>
      {pending ? <Trans>Creating…</Trans> : (submitLabel ?? <Trans>Create node</Trans>)}
    </Button>
  );
  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex max-w-2xl flex-col gap-4"
    >
      {formError !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{formError}</AlertDescription>
        </Alert>
      )}
      <div className="grid gap-4 sm:grid-cols-2">
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${id}-name`}>
            <Trans>Name</Trans>
          </Label>
          <Input
            ref={nameRef}
            id={`${id}-name`}
            name="name"
            maxLength={64}
            defaultValue={defaultName}
            autoComplete="off"
            className="h-10"
            aria-invalid={errors.name !== undefined}
            aria-describedby={errors.name !== undefined ? `${id}-name-error` : undefined}
          />
          {errors.name !== undefined && (
            <p id={`${id}-name-error`} className="text-sm text-destructive">
              {errors.name}
            </p>
          )}
        </div>
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${id}-url`}>
            <Trans>Public URL</Trans>
          </Label>
          <Input
            ref={urlRef}
            id={`${id}-url`}
            name="public_url"
            type="url"
            inputMode="url"
            defaultValue={defaultUrl}
            onChange={(event) => setUrl(event.currentTarget.value)}
            autoComplete="off"
            spellCheck={false}
            placeholder="https://node-1.example.com:8443"
            className="h-10"
            aria-invalid={errors.public_url !== undefined}
            aria-describedby={`${id}-url-hint${errors.public_url !== undefined ? ` ${id}-url-error` : ""}${sameHost ? ` ${id}-same-host` : ""}`}
          />
          <p id={`${id}-url-hint`} className="text-sm text-muted-foreground">
            <Trans>
              The address browsers use to reach the daemon for the console. The daemon listens on
              port 8443 by default.
            </Trans>
          </p>
          {errors.public_url !== undefined && (
            <p id={`${id}-url-error`} className="text-sm text-destructive">
              {errors.public_url}
            </p>
          )}
        </div>
      </div>
      <SameHostWarning nodeUrl={url} local={local} id={`${id}-same-host`} panelUrls={panelUrls} />
      {footer !== undefined ? footer(submit) : <div>{submit}</div>}
    </form>
  );
}
