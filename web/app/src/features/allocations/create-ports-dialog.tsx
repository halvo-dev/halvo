// "Ports anlegen" (SPEC-0005 § Behavior 1, P-09): the create form of the node
// ports page in a dialog instead of a permanent panel on top (audit §3.8).
// Address, CIDR or hostname; ports and ranges; an optional alias. The form
// submits natively (Enter in a field is the browser's implicit submission,
// which IMEs already suppress; MWG ime-safe-enter-submit).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { PlusIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { ALIAS_MAX, parsePorts } from "@/features/allocations/ports";
import { ApiError, api, type Node, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText, idempotencyKey, pointerErrors } from "@/lib/form-errors";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

export function CreatePortsDialog({
  node,
  onCreated,
}: {
  node: Node;
  /** Called with the result line after a successful create (the dialog closes). */
  onCreated: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const formId = useId();
  const [open, setOpen] = useState(false);
  const [ip, setIp] = useState("");
  const [ports, setPorts] = useState("");
  const [alias, setAlias] = useState("");
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const lastAttempt = useRef<{ key: string; body: string } | undefined>(undefined);
  useUnsavedChangesGuard(open && ports.trim() !== "" && !pending);
  const ipRef = useRef<HTMLInputElement>(null);
  const portsRef = useRef<HTMLInputElement>(null);
  const aliasRef = useRef<HTMLInputElement>(null);

  const ipText = t`Enter an IPv4 or IPv6 address, a CIDR block (IPv4 /25 to /32, IPv6 /121 to /128) or a hostname. ::1, link-local and multicast addresses are not allowed.`;
  const portsText = t`Enter ports from 1024 to 65535 or ranges such as 25565-25600 (at most 1,000 ports each, 64 entries). The node's daemon and SFTP ports are not allowed.`;
  const aliasText = t`Enter at most 255 characters without control characters.`;

  function textFor(pointer: string): string | undefined {
    if (pointer === "/ip") return ipText;
    if (pointer === "/ports" || /^\/ports\/\d+$/.test(pointer)) return portsText;
    if (pointer === "/alias") return aliasText;
    return undefined;
  }

  function focusFirst(found: ReadonlyMap<string, string>) {
    if (found.has("/ip")) ipRef.current?.focus();
    else if ([...found.keys()].some((pointer) => pointer.startsWith("/ports")))
      portsRef.current?.focus();
    else if (found.has("/alias")) aliasRef.current?.focus();
  }

  function reset() {
    setIp("");
    setPorts("");
    setAlias("");
    setErrors(new Map());
    setFormError(undefined);
    lastAttempt.current = undefined;
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    const parsed = parsePorts(ports);
    const local = new Map<string, string>();
    if (ip.trim() === "" || ip.trim().length > 253) local.set("/ip", ipText);
    if (parsed.entries.length === 0 || parsed.entries.length > 64 || parsed.invalid.length > 0) {
      local.set("/ports", portsText);
    }
    if ([...alias].length > ALIAS_MAX) local.set("/alias", aliasText);
    setErrors(local);
    if (local.size > 0) {
      focusFirst(local);
      return;
    }
    const body = {
      ip: ip.trim(),
      ports: parsed.entries,
      alias: alias.trim() === "" ? null : alias.trim(),
    };
    setPending(true);
    await attempt(
      async () => {
        const result = await unwrap(
          api.POST("/api/application/nodes/{node_id}/allocations", {
            params: {
              path: { node_id: node.id },
              header: { "Idempotency-Key": idempotencyKey(lastAttempt, body) },
            },
            body,
          }),
        );
        lastAttempt.current = undefined;
        setOpen(false);
        reset();
        onCreated(
          t`Ports created: ${result.created}. Skipped because they already existed: ${result.skipped}.`,
        );
        await queryClient.invalidateQueries({ queryKey: adminKeys.nodeAllocations(node.id) });
      },
      {
        onError: (error) => {
          if (error instanceof ApiError) lastAttempt.current = undefined;
          const mapped = pointerErrors(error, textFor);
          // Collapse /ports/<i> onto the one ports field.
          const collapsed = new Map<string, string>();
          for (const [pointer, text] of mapped.errors) {
            collapsed.set(pointer.startsWith("/ports") ? "/ports" : pointer, text);
          }
          setErrors(collapsed);
          focusFirst(collapsed);
          if (error instanceof ApiError && error.code === "allocation_conflict") {
            setFormError(
              t`A port can exist on the wildcard address (0.0.0.0 or ::) or on concrete addresses of the same family, not both. Nothing was created.`,
            );
          } else if (collapsed.size === 0 || mapped.unmapped) {
            setFormError(failureText(i18n, error, t`The ports could not be created. Try again.`));
          }
        },
        onSettled: () => setPending(false),
      },
    );
  }

  const field = (pointer: string) => {
    const id = `${formId}${pointer.replace("/", "-")}`;
    return {
      id,
      "aria-invalid": errors.has(pointer),
      "aria-describedby": `${id}-hint${errors.has(pointer) ? ` ${id}-error` : ""}`,
    };
  };
  const errorLine = (pointer: string) =>
    errors.has(pointer) ? (
      <p
        id={`${formId}${pointer.replace("/", "-")}-error`}
        className="text-sm break-words text-destructive"
      >
        {errors.get(pointer)}
      </p>
    ) : null;

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && pending) return;
        setOpen(next);
        if (!next) reset();
      }}
    >
      <DialogTrigger render={<Button size="lg" />}>
        <PlusIcon aria-hidden="true" />
        <Trans>Create ports</Trans>
      </DialogTrigger>
      <DialogContent size="md">
        <DialogTitle>{t`Create ports on ${node.name}`}</DialogTitle>
        <DialogDescription>
          <Trans>
            New ports are free until an admin assigns them to a server or an owner takes one from
            the automatic range.
          </Trans>
        </DialogDescription>
        <form
          id={formId}
          aria-label={t`Create ports`}
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => void submit(event)}
          noValidate
        >
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${formId}-ip`}>{t`Address, CIDR or hostname`}</Label>
            <Input
              ref={ipRef}
              {...field("/ip")}
              name="ip"
              value={ip}
              onChange={(event) => setIp(event.currentTarget.value)}
              maxLength={253}
              autoComplete="off"
              spellCheck={false}
              className="h-10 font-mono"
            />
            <p id={`${formId}-ip-hint`} className="text-sm break-words text-muted-foreground">
              <Trans>
                For example 203.0.113.5, 203.0.113.0/28, 2001:db8::5, 0.0.0.0 or play.example.com.
              </Trans>
            </p>
            {errorLine("/ip")}
          </div>
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${formId}-ports`}>{t`Ports`}</Label>
            <Input
              ref={portsRef}
              {...field("/ports")}
              name="ports"
              value={ports}
              onChange={(event) => setPorts(event.currentTarget.value)}
              autoComplete="off"
              spellCheck={false}
              className="h-10 font-mono"
            />
            <p id={`${formId}-ports-hint`} className="text-sm break-words text-muted-foreground">
              <Trans>Separate entries with commas or spaces, for example 25565, 25570-25580.</Trans>
            </p>
            {errorLine("/ports")}
          </div>
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${formId}-alias`}>{t`Alias (optional)`}</Label>
            <Input
              ref={aliasRef}
              {...field("/alias")}
              name="alias"
              value={alias}
              onChange={(event) => setAlias(event.currentTarget.value)}
              maxLength={ALIAS_MAX}
              autoComplete="off"
              className="h-10"
            />
            <p id={`${formId}-alias-hint`} className="text-sm text-muted-foreground">
              <Trans>
                Shown to owners instead of the address, for example a hostname. A hostname above
                becomes the alias when this is empty.
              </Trans>
            </p>
            {errorLine("/alias")}
          </div>
          {formError !== undefined && (
            <p role="alert" className="text-sm break-words text-destructive">
              {formError}
            </p>
          )}
          <DialogFooter>
            <DialogClose
              render={<Button variant="outline" aria-busy={pending} aria-disabled={pending} />}
            >
              <Trans>Cancel</Trans>
            </DialogClose>
            <Button type="submit" aria-busy={pending} aria-disabled={pending}>
              <PlusIcon aria-hidden="true" />
              {pending ? <Trans>Creating…</Trans> : <Trans>Create ports</Trans>}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
