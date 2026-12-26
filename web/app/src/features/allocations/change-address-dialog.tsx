// TASK-0593 (F2-AO-03): move every port of one address of the node to another
// address (bulkUpdateNodeAllocationIP), in a side sheet. It first shows the diff, port
// by port, from the ports the panel lists for both addresses; the panel
// refuses the whole change when any port is in use or already exists on the
// new address, so a blocked preview cannot be applied. The panel checks
// everything again in one transaction.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { ArrowRightIcon, CircleAlertIcon, PencilLineIcon } from "lucide-react";
import { type FormEvent, type RefObject, useEffect, useId, useRef, useState } from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";

import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
} from "@/components/ui/side-sheet";
import { NODE_ALLOCATION_PAGE_SIZE } from "@/features/admin-servers/admin-queries";
import {
  canonicalIp,
  type IpChangePreview,
  type IpChangeRow,
  previewIpChange,
} from "@/features/allocations/ports";
import { Pill } from "@/features/resources/resource-ui";
import { type Allocation, ApiError, api, type Node, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";

/** The contract's bound of one bulk change (AllocationBulkIPUpdateResult.updated). */
const MAX_ROWS = 10_000;
/** Rows the preview lists; the summary counts every row. */
const PREVIEW_ROWS = 200;

/** Every port of the node on `ip`, following the cursor (bounded by MAX_ROWS). */
export async function loadPortsAt(nodeId: string, ip: string): Promise<Allocation[]> {
  const all: Allocation[] = [];
  let cursor: string | undefined;
  do {
    const page = await unwrap(
      api.GET("/api/application/nodes/{node_id}/allocations", {
        params: {
          path: { node_id: nodeId },
          query: {
            limit: NODE_ALLOCATION_PAGE_SIZE,
            ip,
            ...(cursor !== undefined ? { cursor } : {}),
          },
        },
      }),
    );
    // The filter is the panel's; keep only exact matches of the address.
    all.push(...page.data.filter((allocation) => allocation.ip === ip));
    cursor = page.next_cursor ?? undefined;
  } while (cursor !== undefined && all.length < MAX_ROWS);
  return all;
}

type Step =
  | { kind: "edit" }
  | { kind: "loading" }
  | { kind: "preview"; to: string; preview: IpChangePreview };

export function ChangeAddressDialog({
  node,
  ip,
  onChanged,
  onAnnounce,
  doneFocus,
}: {
  node: Node;
  /** The address whose ports move. */
  ip: string;
  onChanged: () => Promise<void>;
  onAnnounce: (message: string) => void;
  /** Where the focus goes after a change (the address group may be gone then). */
  doneFocus: RefObject<HTMLElement | null>;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const [target, setTarget] = useState("");
  const [step, setStep] = useState<Step>({ kind: "edit" });
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [done, setDone] = useState(false);

  function reset() {
    setTarget("");
    setStep({ kind: "edit" });
    setFieldError(undefined);
    setError(undefined);
  }

  async function showPreview(event: FormEvent) {
    event.preventDefault();
    if (step.kind === "loading") return;
    setError(undefined);
    const to = canonicalIp(target);
    if (to === undefined) {
      setFieldError(t`Enter an IPv4 or IPv6 address, without a port or prefix.`);
      inputRef.current?.focus();
      return;
    }
    if (to === ip) {
      setFieldError(t`Enter an address other than ${ip}.`);
      inputRef.current?.focus();
      return;
    }
    setFieldError(undefined);
    setStep({ kind: "loading" });
    await attempt(
      async () => {
        const [from, existing] = await Promise.all([
          loadPortsAt(node.id, ip),
          loadPortsAt(node.id, to),
        ]);
        setStep({ kind: "preview", to, preview: previewIpChange(from, existing, to) });
      },
      {
        onError: (failure) => {
          setStep({ kind: "edit" });
          setError(failureText(i18n, failure, t`The ports could not be loaded. Try again.`));
        },
      },
    );
  }

  async function apply() {
    if (step.kind !== "preview" || pending) return;
    if (step.preview.blocked > 0 || step.preview.moves === 0) return;
    setPending(true);
    setError(undefined);
    const to = step.to;
    await attempt(
      async () => {
        const result = await unwrap(
          api.PATCH("/api/application/nodes/{node_id}/allocations/ip", {
            params: { path: { node_id: node.id } },
            body: { old_ip: ip, new_ip: to },
          }),
        );
        setDone(true);
        setOpen(false);
        reset();
        onAnnounce(t`Ports moved from ${ip} to ${to}: ${result.updated}.`);
        await onChanged();
      },
      {
        onError: (failure) => {
          if (failure instanceof ApiError && failure.code === "allocation_in_use") {
            setError(
              t`A port of ${ip} was assigned or bound in the meantime. Nothing was changed; check the preview again.`,
            );
          } else if (failure instanceof ApiError && failure.code === "allocation_conflict") {
            setError(
              t`${to} collides with an existing port, a wildcard address or the macvlan pool. Nothing was changed.`,
            );
          } else if (
            failure instanceof ApiError &&
            failure.fieldErrors.some((entry) => entry.pointer === "/new_ip")
          ) {
            setStep({ kind: "edit" });
            setFieldError(t`Enter an IPv4 or IPv6 address, without a port or prefix.`);
          } else {
            setError(failureText(i18n, failure, t`The address could not be changed. Try again.`));
          }
        },
        onSettled: () => {
          setPending(false);
        },
      },
    );
  }

  return (
    <>
      <Button
        ref={triggerRef}
        variant="ghost"
        size="sm"
        className="font-normal"
        onClick={() => {
          setDone(false);
          setOpen(true);
        }}
        aria-label={t`Change address: ${ip}`}
      >
        <PencilLineIcon aria-hidden="true" />
        <Trans>Change address</Trans>
      </Button>
      {/* Rule 7: a two-step flow (address, then the diff) opens in a side sheet. */}
      <SideSheet
        open={open}
        dirty={false}
        onOpenChange={(next) => {
          if (!next && pending) return;
          setOpen(next);
          if (!next) reset();
        }}
      >
        <SideSheetContent
          size="md"
          initialFocus={inputRef}
          finalFocus={done ? doneFocus : triggerRef}
        >
          <form
            noValidate
            onSubmit={(event) =>
              step.kind === "preview" ? event.preventDefault() : void showPreview(event)
            }
            className="flex min-h-0 min-w-0 flex-1 flex-col"
          >
            <SideSheetHeader>
              <SideSheetTitle>{t`Change the address ${ip}`}</SideSheetTitle>
              <SideSheetDescription>
                <Trans>
                  Every port of this address moves to the new address. Only free ports can move; the
                  change is applied to all of them or to none.
                </Trans>
              </SideSheetDescription>
            </SideSheetHeader>
            <SideSheetBody className="gap-4">
              {step.kind !== "preview" ? (
                <div className="flex flex-col gap-2">
                  <Label htmlFor={`${formId}-ip`}>{t`New address`}</Label>
                  <Input
                    ref={inputRef}
                    id={`${formId}-ip`}
                    name="new_ip"
                    value={target}
                    onChange={(event) => setTarget(event.currentTarget.value)}
                    autoComplete="off"
                    autoCapitalize="none"
                    spellCheck={false}
                    translate="no"
                    className="h-10 font-mono"
                    aria-invalid={fieldError !== undefined}
                    aria-describedby={fieldError !== undefined ? `${formId}-ip-error` : undefined}
                  />
                  {fieldError !== undefined && (
                    <p id={`${formId}-ip-error`} className="text-sm break-words text-destructive">
                      {fieldError}
                    </p>
                  )}
                </div>
              ) : (
                <PreviewStep ip={ip} to={step.to} preview={step.preview} />
              )}
              {error !== undefined && (
                <p role="alert" className="text-sm break-words text-destructive">
                  {error}
                </p>
              )}
            </SideSheetBody>
            <SideSheetFooter>
              {step.kind !== "preview" ? (
                <>
                  <SideSheetClose render={<Button type="button" variant="outline" />}>
                    <Trans>Cancel</Trans>
                  </SideSheetClose>
                  <Button
                    type="submit"
                    aria-busy={step.kind === "loading"}
                    aria-disabled={step.kind === "loading"}
                  >
                    {step.kind === "loading" ? (
                      <Trans>Loading the preview…</Trans>
                    ) : (
                      <Trans>Show preview</Trans>
                    )}
                  </Button>
                </>
              ) : (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    aria-disabled={pending}
                    onClick={() => {
                      if (pending) return;
                      setStep({ kind: "edit" });
                      setError(undefined);
                      requestAnimationFrame(() => inputRef.current?.focus());
                    }}
                  >
                    <Trans>Back</Trans>
                  </Button>
                  <Button
                    type="button"
                    aria-busy={pending}
                    aria-disabled={pending}
                    disabled={step.preview.blocked > 0 || step.preview.moves === 0}
                    onClick={() => void apply()}
                  >
                    {pending ? <Trans>Changing…</Trans> : <Trans>Change address</Trans>}
                  </Button>
                </>
              )}
            </SideSheetFooter>
          </form>
        </SideSheetContent>
      </SideSheet>
    </>
  );
}

function PreviewStep({ ip, to, preview }: { ip: string; to: string; preview: IpChangePreview }) {
  const { t } = useLingui();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  // The input and its button are gone once the preview shows: keep the focus in the sheet.
  useEffect(() => {
    headingRef.current?.focus();
  }, []);
  const shown = preview.rows.slice(0, PREVIEW_ROWS);
  const blocked = preview.blocked > 0;
  const empty = preview.rows.length === 0;
  return (
    <div className="flex min-w-0 flex-col gap-3" data-ip-preview="">
      <h3 ref={headingRef} id={headingId} className="font-medium" tabIndex={-1}>
        {t`Preview`}
      </h3>
      {empty ? (
        <p className="text-sm text-muted-foreground">
          <Trans>{ip} has no ports on this node; there is nothing to move.</Trans>
        </p>
      ) : (
        <p className="text-sm" data-ip-summary="">
          <Plural
            value={preview.moves}
            one={`# port moves from ${ip} to ${to}.`}
            other={`# ports move from ${ip} to ${to}.`}
          />
        </p>
      )}
      {blocked && (
        <Alert variant="destructive" data-ip-blocked="">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Plural
              value={preview.blocked}
              one="# port blocks the change"
              other="# ports block the change"
            />
          </AlertTitle>
          <AlertDescription>
            <Trans>
              The panel changes all ports or none. Free the ports in use, or delete the ports that
              already exist on the new address, then try again.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      {!empty && (
        // No scroll box of its own: the sheet body scrolls, so no extra focus stop.
        <ul aria-labelledby={headingId} className="flex flex-col divide-y rounded-lg border">
          {shown.map((row) => (
            <DiffRow key={row.allocation.id} row={row} />
          ))}
        </ul>
      )}
      {preview.rows.length > shown.length && (
        <p className="text-sm text-muted-foreground">
          <Trans>
            The first {shown.length} of {preview.rows.length} ports are listed; the counts cover all
            of them.
          </Trans>
        </p>
      )}
    </div>
  );
}

function DiffRow({ row }: { row: IpChangeRow }) {
  const { t } = useLingui();
  const port = row.allocation.port;
  return (
    <li
      className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm"
      data-ip-row={row.kind}
    >
      <span translate="no" className="font-mono break-all text-muted-foreground line-through">
        {row.allocation.ip}:{port}
      </span>
      <ArrowRightIcon aria-hidden="true" className="size-3.5 shrink-0" />
      <span className="sr-only">{t`becomes`}</span>
      <span translate="no" className="font-mono font-medium break-all">
        {row.to}:{port}
      </span>
      {row.kind === "in_use" && (
        <Pill tone="bad">
          {row.allocation.server_name !== null
            ? t`In use by ${row.allocation.server_name}`
            : t`In use`}
        </Pill>
      )}
      {row.kind === "conflict" && <Pill tone="bad">{t`Already exists`}</Pill>}
    </li>
  );
}
