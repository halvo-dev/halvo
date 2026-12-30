// The dialog that changes a node's name and address (TASK-0704). Before a new
// address is saved the panel asks it whether this node answers there. Anything
// but a clean answer becomes a warning and the button asks again: the panel can
// be in another network than the browsers, so the person decides, not the check.
// The certificate stays on the node; the panel cannot change it.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, RotateCwIcon, TriangleAlertIcon, XIcon } from "lucide-react";
import {
  type FormEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { NodeAddress } from "@/features/nodes/node-address";
import {
  type AddressVerdict,
  addressVerdict,
  type CertificateNote,
  certificateNote,
  hostOfNodeUrl,
  isNodeName,
  isNodeUrl,
  NODE_NAME_MAX,
  sameNodeUrl,
} from "@/features/nodes/node-identity-model";
import { nodeKeys } from "@/features/nodes/node-queries";
import { SameHostWarning, usePanelUrls } from "@/features/nodes/same-host-warning";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { headingFocusClass, regionFocusClass } from "@/lib/focus";
import { failureText, pointerErrors } from "@/lib/form-errors";
import { hasIpv6Literal } from "@/lib/node-trust";
import { reloadPage } from "@/lib/reload-page";
import { sharesPanelHost } from "@/lib/same-host";
import { cn } from "@/lib/utils";

type Errors = { name?: string | undefined; address?: string | undefined };
/** What the person has to know before this address is saved. */
type Warning = { address: string; verdict: Exclude<AddressVerdict, "fine"> | "ipv6_literal" };

export function NodeIdentityDialog({
  node,
  mayMove,
  returnFocus,
  onSaved,
  onClosed,
}: {
  node: Node;
  /** Root admins only: the address is changed too. */
  mayMove: boolean;
  returnFocus: RefObject<HTMLElement | null>;
  /** Says what was saved, for the page behind the dialog. */
  onSaved: (message: string) => void;
  /** The dialog is gone (after its exit). */
  onClosed: () => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const queryClient = useQueryClient();
  const panelUrls = usePanelUrls();
  const popup = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(true);
  // Hidden while the sudo dialog asks in between (SPEC-0009 D9).
  const [hidden, setHidden] = useState(false);
  // As the dialog was opened: what somebody else changes meanwhile is not a
  // change of this person and must not be taken back.
  const [before] = useState({ name: node.name, address: node.public_url });
  const [name, setName] = useState(before.name);
  const [address, setAddress] = useState(before.address);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState<"checking" | "saving" | undefined>(undefined);
  const [warning, setWarning] = useState<Warning | undefined>(undefined);
  const [note, setNote] = useState<CertificateNote | undefined>(undefined);
  const [moved, setMoved] = useState<string | undefined>(undefined);
  const [focusRequest, setFocusRequest] = useState(0);

  const nextName = name.trim();
  const nextAddress = address.trim();
  const moves = mayMove && !sameNodeUrl(nextAddress, before.address);
  const warned = moves && warning?.address === nextAddress ? warning : undefined;
  const sameHost = mayMove && sharesPanelHost(nextAddress, panelUrls);
  const nameError = t`Enter a name with 1 to 64 characters.`;

  // To the first wrong field, the warning or the title of the result.
  useEffect(() => {
    if (focusRequest > 0) focusTarget(popup.current)?.focus();
  }, [focusRequest]);
  const moveFocus = () => setFocusRequest((value) => value + 1);
  const warn = (verdict: Warning["verdict"]) => {
    setWarning({ address: nextAddress, verdict });
    moveFocus();
  };

  function refuse(found: Errors) {
    setErrors(found);
    moveFocus();
  }

  function saveFailed(error: unknown) {
    if (error instanceof SudoCancelled) return;
    const conflict = error instanceof ApiError && error.code === "conflict";
    const { errors: found, unmapped } = pointerErrors(error, (pointer) => {
      if (pointer === "/name")
        return conflict ? t`A node with this name already exists.` : nameError;
      if (pointer !== "/public_url") return undefined;
      return conflict
        ? t`Another node already has this address.`
        : t`Enter an https address of at most 255 bytes (http only in development on this machine).`;
    });
    if (found.size > 0 && !unmapped) {
      refuse({ name: found.get("/name"), address: found.get("/public_url") });
      return;
    }
    setFormError(
      failureText(
        i18n,
        error,
        t`The node could not be changed. Check your connection and try again.`,
      ),
    );
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending !== undefined) return;
    setFormError(undefined);
    const found: Errors = {
      ...(isNodeName(nextName) ? {} : { name: nameError }),
      ...(moves && !isNodeUrl(nextAddress)
        ? { address: t`Enter the node's address, for example https://node-1.example.com:8443.` }
        : {}),
    };
    if (Object.keys(found).length > 0) return refuse(found);
    setErrors({});
    const body: Schemas["NodeIdentityUpdate"] = {
      ...(nextName !== before.name ? { name: nextName } : {}),
      ...(moves ? { public_url: nextAddress } : {}),
    };
    if (Object.keys(body).length === 0) return setOpen(false);
    const path = { node_id: node.id };
    const dialog = {
      setHidden,
      // The dialog is hidden already, so it has no exit that would report it.
      close: () => {
        setOpen(false);
        onClosed();
      },
    };
    await attempt(
      async () => {
        if (moves && warned === undefined) {
          setNote(undefined);
          // Whoever answers there: no browser goes to it.
          if (hasIpv6Literal(nextAddress)) return warn("ipv6_literal");
          setPending("checking");
          const check = await sudo.retryInDialog(
            () =>
              unwrap(
                api.POST("/api/application/nodes/{node_id}/identity/check", {
                  params: { path },
                  body: { public_url: nextAddress },
                }),
              ),
            dialog,
          );
          if (check === undefined) return;
          setNote(certificateNote(check));
          const verdict = addressVerdict(check, Date.now());
          if (verdict !== "fine") return warn(verdict);
        }
        setPending("saving");
        const updated = await sudo.retryInDialog(
          () =>
            unwrap(
              api.PATCH("/api/application/nodes/{node_id}/identity", { params: { path }, body }),
            ),
          dialog,
        );
        if (updated === undefined) return;
        queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
        void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
        if (moves) {
          onSaved(t`The address was changed.`);
          setMoved(updated.public_url);
          moveFocus();
        } else {
          onSaved(t`The name was changed.`);
          setOpen(false);
        }
      },
      { onError: saveFailed, onSettled: () => setPending(undefined) },
    );
  }

  function submitLabel(): string {
    if (pending === "checking") return t`Checking…`;
    if (pending === "saving") return t`Saving…`;
    if (warned !== undefined) return t`Save anyway`;
    return moves ? t`Check and save` : t`Save`;
  }

  return (
    <Dialog
      open={open && !hidden}
      onOpenChange={(next) => {
        // Open while a request runs, so neither its error nor its result gets lost.
        if (!next && pending === undefined) setOpen(false);
      }}
      onOpenChangeComplete={(next) => {
        if (!next && !hidden) onClosed();
      }}
      disablePointerDismissal
    >
      <DialogContent
        ref={popup}
        size="md"
        className="gap-5"
        initialFocus={() => focusTarget(popup.current) ?? true}
        finalFocus={hidden ? false : returnFocus}
        // Without its exit when the sudo dialog takes over: a quick answer there
        // would return the focus into this dialog while it fades out, and lose it.
        style={hidden ? { animation: "none" } : undefined}
        data-node-identity-dialog={moved === undefined ? "form" : "moved"}
      >
        {moved !== undefined ? (
          <Moved address={moved} note={note} />
        ) : (
          <>
            <div className="flex min-w-0 flex-col gap-1 pe-10">
              <DialogTitle className="text-lg">
                {mayMove ? t`Change name and address` : t`Change the name`}
              </DialogTitle>
              {mayMove ? (
                <DialogDescription>
                  <Trans>
                    To move the node to another address, set the address up on the node first. Its
                    certificate must be valid for the new host name, and the panel cannot change it.
                  </Trans>
                </DialogDescription>
              ) : (
                <DialogDescription>
                  <Trans>The name is shown to everyone who can see this node.</Trans>
                </DialogDescription>
              )}
            </div>
            <form
              noValidate
              onSubmit={(event) => void submit(event)}
              className="flex min-w-0 flex-col gap-4"
            >
              {formError !== undefined && (
                <Alert variant="destructive">
                  <CircleAlertIcon aria-hidden="true" />
                  <AlertDescription>{formError}</AlertDescription>
                </Alert>
              )}
              <div className="flex min-w-0 flex-col gap-2">
                <Label htmlFor={`${id}-name`}>
                  <Trans>Name</Trans>
                </Label>
                <Input
                  id={`${id}-name`}
                  value={name}
                  maxLength={NODE_NAME_MAX}
                  onChange={(event) => setName(event.currentTarget.value)}
                  autoComplete="off"
                  spellCheck={false}
                  className="h-10"
                  aria-invalid={errors.name !== undefined}
                  aria-describedby={errors.name !== undefined ? `${id}-name-error` : undefined}
                />
                {errors.name !== undefined && (
                  <p id={`${id}-name-error`} className="text-sm break-words text-destructive">
                    {errors.name}
                  </p>
                )}
              </div>
              {mayMove && (
                <div className="flex min-w-0 flex-col gap-2">
                  <Label htmlFor={`${id}-address`}>
                    <Trans>Address</Trans>
                  </Label>
                  <Input
                    id={`${id}-address`}
                    type="url"
                    inputMode="url"
                    value={address}
                    onChange={(event) => setAddress(event.currentTarget.value)}
                    autoComplete="off"
                    autoCapitalize="none"
                    spellCheck={false}
                    className="h-10"
                    aria-invalid={errors.address !== undefined}
                    aria-describedby={describedBy([
                      `${id}-address-hint`,
                      errors.address !== undefined && `${id}-address-error`,
                      sameHost && `${id}-same-host`,
                    ])}
                  />
                  <p id={`${id}-address-hint`} className="text-sm text-muted-foreground">
                    <Trans>
                      Consoles, uploads and downloads go to this address. Transfers that are running
                      now still use the old one. Pages that are open now ask for a reload.
                    </Trans>
                  </p>
                  {errors.address !== undefined && (
                    <p id={`${id}-address-error`} className="text-sm break-words text-destructive">
                      {errors.address}
                    </p>
                  )}
                </div>
              )}
              {mayMove && (
                <SameHostWarning
                  nodeUrl={nextAddress}
                  panelUrls={panelUrls}
                  id={`${id}-same-host`}
                />
              )}
              {warned !== undefined && <AddressWarning id={`${id}-warning`} warning={warned} />}
              <p role="status" className="sr-only">
                {pending === "checking" ? t`Checking the address…` : ""}
              </p>
              <DialogFooter>
                <DialogClose
                  aria-disabled={pending !== undefined}
                  render={<Button type="button" variant="outline" />}
                >
                  <Trans>Cancel</Trans>
                </DialogClose>
                <Button
                  type="submit"
                  size="wrap"
                  aria-busy={pending !== undefined}
                  aria-disabled={pending !== undefined}
                >
                  {submitLabel()}
                </Button>
              </DialogFooter>
            </form>
          </>
        )}
        {/* Last in the DOM, so the first field (not this) takes the initial focus. */}
        <DialogClose
          className={cn(
            buttonVariants({ variant: "ghost", size: "icon" }),
            "absolute top-2.5 end-2.5 size-10",
          )}
          aria-label={t`Close`}
        >
          <XIcon aria-hidden="true" />
        </DialogClose>
      </DialogContent>
    </Dialog>
  );
}

/** What takes the focus after a step: a wrong field, the warning, or the title of the result. */
function focusTarget(popup: HTMLElement | null): HTMLElement | null {
  return (
    popup?.querySelector<HTMLElement>('[aria-invalid="true"]') ??
    popup?.querySelector<HTMLElement>("[data-step-focus]") ??
    null
  );
}

function describedBy(ids: readonly (string | false)[]): string {
  return ids.filter((value) => value !== false).join(" ");
}

/**
 * Takes the focus instead of being a live region: the button behind it means
 * something else now, so a second Enter must not confirm what nobody has read.
 */
function AddressWarning({ id, warning }: { id: string; warning: Warning }) {
  const host = <NodeAddress address={hostOfNodeUrl(warning.address)} />;
  return (
    <Callout
      variant="warning"
      role="group"
      tabIndex={-1}
      data-step-focus=""
      data-address-verdict={warning.verdict}
      aria-labelledby={`${id}-title`}
      aria-describedby={`${id}-text`}
      className={regionFocusClass}
      icon={<TriangleAlertIcon aria-hidden="true" />}
      title={
        <span id={`${id}-title`}>
          <WarningTitle verdict={warning.verdict} />
        </span>
      }
      description={
        <span id={`${id}-text`}>
          <WarningText verdict={warning.verdict} host={host} />
        </span>
      }
    />
  );
}

function WarningTitle({ verdict }: { verdict: Warning["verdict"] }) {
  switch (verdict) {
    case "other_name":
      return <Trans>The certificate is not valid for this address</Trans>;
    case "expired":
      return <Trans>The certificate has expired</Trans>;
    case "not_yet_valid":
      return <Trans>The certificate is not valid yet</Trans>;
    case "other_certificate":
      return <Trans>Another certificate answers at this address</Trans>;
    case "unreachable":
      return <Trans>The panel gets no answer at this address</Trans>;
    case "blocked":
      return <Trans>The panel cannot check this address</Trans>;
    case "unknown_key":
      return <Trans>The panel does not know the node's certificate yet</Trans>;
    case "ipv6_literal":
      return <Trans>Browsers do not connect to an IPv6 address</Trans>;
  }
}

function WarningText({ verdict, host }: { verdict: Warning["verdict"]; host: ReactNode }) {
  switch (verdict) {
    case "other_name":
      return (
        <Trans>
          The node answers at {host}, but its certificate does not name this host. Browsers refuse
          the console and the files until you change the certificate on the node.
        </Trans>
      );
    case "expired":
      return (
        <Trans>
          The node answers at {host}, but browsers refuse the console and the files until you renew
          its certificate on the node.
        </Trans>
      );
    case "not_yet_valid":
      return (
        <Trans>
          The node answers at {host}, but browsers refuse the console and the files until its
          certificate is valid. Check the date and the time on the node and on this device.
        </Trans>
      );
    case "other_certificate":
      return (
        <Trans>
          That is normal when a proxy or a CDN with its own certificate stands in front of the node.
          Otherwise another machine answers at {host}, and browsers would send it the access of the
          users to their servers.
        </Trans>
      );
    case "unreachable":
      return (
        <Trans>
          Nothing answered at {host} over an encrypted connection. Check the address, the DNS entry
          and the firewall. If the panel is in another network, browsers may still reach the node.
        </Trans>
      );
    case "blocked":
      return (
        <Trans>
          The panel never connects to its own machine, to reserved addresses or without encryption.
          Make sure that browsers on other devices reach the node at {host}.
        </Trans>
      );
    case "unknown_key":
      return (
        <Trans>
          The node reports its certificate when it connects. Until then the panel cannot tell
          whether this node or another machine answers at {host}.
        </Trans>
      );
    case "ipv6_literal":
      return (
        <Trans>
          Browsers let the panel connect only to nodes with a host name or an IPv4 address, so the
          console and the files would not open at {host}. Create an AAAA record for the node and
          enter its host name.
        </Trans>
      );
  }
}

/** The page still holds the policy for the old address, so the browser has to load it again. */
function Moved({ address, note }: { address: string; note: CertificateNote | undefined }) {
  const { t } = useLingui();
  const host = <NodeAddress address={hostOfNodeUrl(address)} />;
  const refused = hasIpv6Literal(address);
  return (
    <>
      <div className="flex min-w-0 flex-col gap-1 pe-10">
        <DialogTitle
          tabIndex={-1}
          data-step-focus=""
          className={cn("text-lg", headingFocusClass)}
        >{t`The address was changed`}</DialogTitle>
        <DialogDescription render={<div className="flex flex-col gap-2" />}>
          <p>
            {refused ? (
              <Trans>
                Browsers do not connect to {host}. The console and the files stay closed until the
                node has an address with a host name.
              </Trans>
            ) : (
              <Trans>
                Browsers now go to {host}. Pages that are open now, including this one, have to be
                reloaded before they can connect to it.
              </Trans>
            )}
          </p>
          {note === "self_signed" && (
            <p>
              <Trans>
                The certificate is self-signed, so every browser has to accept it once more for the
                new address.
              </Trans>
            </p>
          )}
          {note === "unknown_authority" && (
            <p>
              <Trans>
                An authority the panel does not know signed the certificate. Every browser without
                this authority has to accept the certificate once more for the new address.
              </Trans>
            </p>
          )}
        </DialogDescription>
      </div>
      <DialogFooter>
        <DialogClose render={<Button type="button" variant="outline" />}>
          <Trans>Close</Trans>
        </DialogClose>
        {!refused && (
          <Button type="button" size="wrap" onClick={reloadPage}>
            <RotateCwIcon aria-hidden="true" />
            <Trans>Reload the page</Trans>
          </Button>
        )}
      </DialogFooter>
    </>
  );
}
