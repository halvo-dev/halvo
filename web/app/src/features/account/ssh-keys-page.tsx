// `/account/ssh-keys` (SPEC-0009 D21, D23, D42, D72; AC-15, TASK-0153): the
// SSH keys for SFTP and the key-only SFTP mode. Adding and removing a key need
// sudo (D9); removing one ends every SFTP session and every other session of
// the account (D72). The password SFTP switch needs no sudo (D23, access class
// `account_settings`). SSH public keys are no secrets, but the pasted line
// stays in the form only and is never written to storage or a URL (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, KeyRoundIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { SettingsSwitch } from "@/components/layout/settings-layout";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { AccountNav } from "@/features/account/account-nav";
import {
  accountQueryKey,
  accountQueryOptions,
  mfaStatusQueryOptions,
  sshKeysQueryOptions,
} from "@/features/account/account-queries";
import {
  Badge,
  changeFailureText,
  QueryFrame,
  SectionCard,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { useSudo } from "@/features/auth/sudo";
import { textareaClass } from "@/features/eggs/form-fields";
import { type Account, ApiError, api, type MfaStatus, type Schemas, unwrap } from "@/lib/api";
import { headingFocusClass } from "@/lib/focus";
import { failureText } from "@/lib/form-errors";
import { formatBytes, formatDateTime, getDisplayTimeZone } from "@/lib/format";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

type SshKey = Schemas["SshKey"];
type SshKeyType = Schemas["SshKeyType"];

/** D21: the limits the form checks before sending (the panel decides). */
export const SSH_KEY_LIMIT = 50;
export const SSH_KEY_NAME_MAX = 64;
export const SSH_KEY_LINE_MAX_BYTES = 16_384;
/** A parser `detail` longer than this is cut before it is shown (defence in depth). */
const DETAIL_MAX = 300;

/** Key files that are not one OpenSSH public key line. */
export function keyFileFormat(text: string): "private" | "rfc4716" | "pem" | undefined {
  const value = text.trim();
  if (/^PuTTY-User-Key-File-/.test(value) || /^-{4,5} ?BEGIN [A-Z0-9 ]*PRIVATE KEY/.test(value)) {
    return "private";
  }
  if (/^-{4} BEGIN SSH2 PUBLIC KEY/.test(value)) return "rfc4716";
  if (/^-{4,5} ?BEGIN /.test(value)) return "pem";
  return undefined;
}

/** The accepted types of D21, in the order the hint names them. */
export const SSH_KEY_TYPES: readonly SshKeyType[] = [
  "ssh-ed25519",
  "ecdsa-sha2-nistp256",
  "ecdsa-sha2-nistp384",
  "ecdsa-sha2-nistp521",
  "ssh-rsa",
  "sk-ssh-ed25519@openssh.com",
  "sk-ecdsa-sha2-nistp256@openssh.com",
];

function isKeyType(value: string): value is SshKeyType {
  return (SSH_KEY_TYPES as readonly string[]).includes(value);
}

/** The human name of a key type (the raw type is shown next to it). */
function useTypeLabel() {
  const { t } = useLingui();
  return (type: SshKeyType): string => {
    switch (type) {
      case "ssh-ed25519":
        return "Ed25519";
      case "ecdsa-sha2-nistp256":
        return "ECDSA P-256";
      case "ecdsa-sha2-nistp384":
        return "ECDSA P-384";
      case "ecdsa-sha2-nistp521":
        return "ECDSA P-521";
      case "ssh-rsa":
        return "RSA";
      case "sk-ssh-ed25519@openssh.com":
        return t`Ed25519 security key`;
      case "sk-ecdsa-sha2-nistp256@openssh.com":
        return t`ECDSA P-256 security key`;
    }
  };
}

/** The parts of one authorized_keys line: type, key and the optional comment. */
export function splitKeyLine(line: string): { type: string; comment: string } {
  const parts = line.trim().split(/\s+/);
  return { type: parts[0] ?? "", comment: parts.slice(2).join(" ") };
}

async function createKey(body: Schemas["SshKeyCreate"]): Promise<SshKey> {
  return unwrap(api.POST("/api/client/account/ssh-keys", { body }));
}

async function deleteKey(id: string): Promise<void> {
  await unwrap(
    api.DELETE("/api/client/account/ssh-keys/{ssh_key_id}", {
      params: { path: { ssh_key_id: id } },
    }),
  );
}

export function AccountSshKeysPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const keys = useQuery(sshKeysQueryOptions);
  const count = keys.data?.data.length;
  // The add form is opened from the key list and from the SFTP section's call to action.
  const [adding, setAdding] = useState(false);
  const canAdd = count !== undefined && count < SSH_KEY_LIMIT && !adding;
  return (
    <>
      <PageHeader title={t`SSH keys`} meta={user?.username} tabs={<AccountNav />} />
      <div className="grid min-w-0 gap-6 min-[100rem]:grid-cols-[minmax(0,1fr)_20rem] min-[100rem]:items-start">
        <div className="flex min-w-0 flex-col gap-6">
          <SshKeysSection adding={adding} setAdding={setAdding} />
        </div>
        <aside aria-label={t`SFTP sign-in`} className="min-w-0">
          <SftpLoginSection
            keyCount={count}
            onAddKey={canAdd ? () => setAdding(true) : undefined}
          />
        </aside>
      </div>
    </>
  );
}

function SshKeysSection({
  adding,
  setAdding,
}: {
  adding: boolean;
  setAdding: (adding: boolean) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const keys = useQuery(sshKeysQueryOptions);
  const [removing, setRemoving] = useState<SshKey | undefined>(undefined);
  // Kept after closing so the dialog does not flash empty during the exit animation.
  const [asked, setAsked] = useState<SshKey | undefined>(undefined);
  const removingName = asked?.name ?? "";
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const addButtonRef = useRef<HTMLButtonElement>(null);
  const limitId = useId();
  const sectionId = useId();
  // After a removal the row is gone: focus moves to the add button instead.
  const removedRef = useRef(false);
  const all = keys.data?.data ?? [];
  const full = all.length >= SSH_KEY_LIMIT;

  async function askRemove(key: SshKey) {
    setFailure(undefined);
    setNotice(undefined);
    try {
      if (await sudo.ensure()) {
        setAsked(key);
        setRemoving(key);
      }
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  // Closing the form removes the focused element: focus the add button once it is back.
  const [focusAdd, setFocusAdd] = useState(false);
  useEffect(() => {
    if (!focusAdd || adding || addButtonRef.current === null) return;
    addButtonRef.current.focus();
    setFocusAdd(false);
  }, [focusAdd, adding]);

  function closeForm() {
    setAdding(false);
    setFocusAdd(true);
  }

  // One add button at a time: in the header beside the list, or in the empty state.
  const addButton = (
    <Button
      ref={addButtonRef}
      disabled={full}
      aria-describedby={full ? limitId : undefined}
      onClick={() => {
        setFailure(undefined);
        setNotice(undefined);
        setAdding(true);
      }}
    >
      <PlusIcon aria-hidden="true" />
      <Trans>Add SSH key</Trans>
    </Button>
  );

  return (
    <>
      {adding && (
        <AddKeyForm
          onCancel={closeForm}
          onAdded={async (key) => {
            setNotice(t`The SSH key “${key.name}” was added.`);
            // The list first, then close: the add button moves from the empty
            // state to the list header with the first key, and focus must land
            // on the one that stays.
            await queryClient.invalidateQueries({ queryKey: sshKeysQueryOptions.queryKey });
            closeForm();
          }}
        />
      )}
      <section aria-labelledby={`${sectionId}-title`} className="flex min-w-0 flex-col gap-4">
        <div className="flex flex-wrap items-end justify-between gap-x-6 gap-y-3">
          <div className="flex min-w-0 flex-1 basis-80 flex-col gap-1">
            <h2 id={`${sectionId}-title`} className="text-section break-words">
              {t`Your SSH keys`}
            </h2>
            <p className="max-w-prose text-sm break-words text-muted-foreground">
              <Trans>
                With an SSH key you sign in to SFTP without your password. The panel keeps only the
                public key; your private key never leaves your computer.
              </Trans>
            </p>
          </div>
          {!adding && all.length > 0 && <div className="shrink-0">{addButton}</div>}
        </div>
        {failure !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
        <p role="status" className="text-sm break-words empty:sr-only">
          {notice ?? ""}
        </p>
        {keys.isPending ? (
          <SshKeysSkeleton label={t`Loading your SSH keys…`} />
        ) : (
          <QueryFrame
            query={keys}
            loadingLabel={t`Loading your SSH keys…`}
            errorTitle={t`Your SSH keys could not be loaded`}
          >
            {() => (
              <div className="flex min-w-0 flex-col gap-3">
                {all.length === 0 ? (
                  <EmptyState
                    icon={<KeyRoundIcon />}
                    titleAs="h3"
                    title={t`No SSH keys yet`}
                    description={
                      <Trans>
                        You have no SSH keys yet. Add the public key of your computer, for example
                        the content of ~/.ssh/id_ed25519.pub.
                      </Trans>
                    }
                    action={adding ? undefined : addButton}
                  />
                ) : (
                  <SshKeysTable keys={all} onRemove={(key) => void askRemove(key)} />
                )}
                <p
                  id={limitId}
                  className={cn(
                    "text-sm break-words",
                    full ? "font-medium text-warning" : "text-muted-foreground",
                  )}
                >
                  {full
                    ? t`You have reached the limit of ${SSH_KEY_LIMIT} SSH keys. Remove a key you no longer use to add a new one.`
                    : t`${all.length} of ${SSH_KEY_LIMIT} SSH keys`}
                </p>
              </div>
            )}
          </QueryFrame>
        )}
      </section>
      <SudoConfirmDialog
        open={removing !== undefined}
        onOpenChange={(open) => {
          if (!open) setRemoving(undefined);
        }}
        title={t`Remove the SSH key “${removingName}”?`}
        description={
          <>
            {asked !== undefined && (
              // Two keys may carry the same name; the fingerprint tells them apart.
              <p translate="no" className="font-mono break-all text-foreground">
                {asked.fingerprint}
              </p>
            )}
            <p>
              <Trans>
                The key can no longer be used to sign in to SFTP. For your security every other
                session of your account must sign in again, and running consoles, file transfers and
                SFTP connections end.
              </Trans>
            </p>
          </>
        }
        confirmLabel={t`Remove key`}
        pendingLabel={t`Removing…`}
        finalFocus={() => {
          if (!removedRef.current) return true;
          removedRef.current = false;
          return addButtonRef.current ?? true;
        }}
        onConfirm={async () => {
          if (removing === undefined) return;
          await deleteKey(removing.id);
          removedRef.current = true;
          setNotice(t`The SSH key “${removing.name}” was removed.`);
          await queryClient.invalidateQueries({ queryKey: sshKeysQueryOptions.queryKey });
        }}
      />
    </>
  );
}

// The stacked layout (MWG responsive-table, as on the admin backups list):
// below 40 rem of container width the head row is hidden and every cell names
// its column through `data-label`.
const stack = {
  table: "@max-2xl/ssh:block",
  head: "@max-2xl/ssh:hidden",
  body: "@max-2xl/ssh:block",
  row: "@max-2xl/ssh:grid @max-2xl/ssh:grid-cols-2 @max-2xl/ssh:gap-x-4 @max-2xl/ssh:gap-y-3 @max-2xl/ssh:px-4 @max-2xl/ssh:py-3.5",
  cell: "@max-2xl/ssh:block @max-2xl/ssh:min-w-0 @max-2xl/ssh:p-0 @max-2xl/ssh:pointer-coarse:py-0 @max-2xl/ssh:text-left @max-2xl/ssh:whitespace-normal @max-2xl/ssh:before:block @max-2xl/ssh:before:text-xs @max-2xl/ssh:before:font-normal @max-2xl/ssh:before:text-muted-foreground @max-2xl/ssh:before:content-[attr(data-label)]",
  wide: "@max-2xl/ssh:col-span-2",
} as const;

/** Characters of the fingerprint that always stay visible at its end. */
const FINGERPRINT_TAIL = 8;

function SshKeysTable({ keys, onRemove }: { keys: SshKey[]; onRemove: (key: SshKey) => void }) {
  const { t } = useLingui();
  const captionId = useId();
  return (
    <div className="@container/ssh min-w-0">
      <TableFrame role="region" aria-labelledby={captionId} tabIndex={0}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`SSH keys`}
          </TableCaption>
          <TableHeader className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`Name`}</TableHead>
              <TableHead scope="col">{t`Type`}</TableHead>
              <TableHead scope="col">{t`Fingerprint`}</TableHead>
              <TableHead scope="col">{t`Added`}</TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {keys.map((key) => (
              <KeyRow key={key.id} sshKey={key} onRemove={() => onRemove(key)} />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function KeyRow({ sshKey, onRemove }: { sshKey: SshKey; onRemove: () => void }) {
  const { t, i18n } = useLingui();
  const typeLabel = useTypeLabel();
  const fingerprint = sshKey.fingerprint;
  const cut = Math.max(0, fingerprint.length - FINGERPRINT_TAIL);
  return (
    <TableRow data-ssh-key={sshKey.id} className={stack.row}>
      <TableHead
        scope="row"
        className={cn(
          stack.cell,
          stack.wide,
          "max-w-80 min-w-40 py-3 text-sm font-medium whitespace-normal hyphens-manual text-foreground",
        )}
      >
        <span className="break-words">{sshKey.name}</span>
      </TableHead>
      <TableCell data-label={t`Type`} className={cn(stack.cell, "whitespace-nowrap")}>
        <Badge>{typeLabel(sshKey.type)}</Badge>
      </TableCell>
      <TableCell data-label={t`Fingerprint`} className={cn(stack.cell, stack.wide)}>
        {/* Truncated in the middle on wide tables (the start and the end are what
            people compare); the whole text stays in the DOM for copying and
            screen readers, and wraps in full in the stacked layout. */}
        <span
          translate="no"
          title={fingerprint}
          className="flex max-w-64 min-w-0 font-mono text-[0.8125rem] @max-2xl/ssh:block @max-2xl/ssh:max-w-none @max-2xl/ssh:break-all"
        >
          <span className="truncate @max-2xl/ssh:overflow-visible @max-2xl/ssh:whitespace-normal">
            {fingerprint.slice(0, cut)}
          </span>
          <span className="shrink-0">{fingerprint.slice(cut)}</span>
        </span>
      </TableCell>
      <TableCell data-label={t`Added`} className={cn(stack.cell, "whitespace-nowrap")}>
        <time dateTime={sshKey.created_at} title={formatDateTime(sshKey.created_at, i18n.locale)}>
          {formatDay(sshKey.created_at, i18n.locale)}
        </time>
      </TableCell>
      <TableCell className={cn(stack.cell, stack.wide, "w-0 py-1.5 @max-2xl/ssh:w-auto")}>
        <span className="flex justify-end @max-2xl/ssh:justify-start">
          <Button
            variant="ghost"
            aria-label={t`Remove SSH key ${sshKey.name}`}
            className="size-10 px-0 text-muted-foreground hover:text-destructive @max-2xl/ssh:w-auto @max-2xl/ssh:px-2.5"
            onClick={onRemove}
          >
            <Trash2Icon aria-hidden="true" />
            <span aria-hidden="true" className="hidden @max-2xl/ssh:inline">
              {t`Remove`}
            </span>
          </Button>
        </span>
      </TableCell>
    </TableRow>
  );
}

/** A day in the account's time zone, without the time. */
function formatDay(iso: string, locale: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const timeZone = getDisplayTimeZone();
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    ...(timeZone !== undefined ? { timeZone } : {}),
  }).format(date);
}

/** The table while the keys load: the frame and two rows of bars. */
function SshKeysSkeleton({ label }: { label: string }) {
  return (
    <div aria-busy="true" className="min-w-0 overflow-hidden rounded-xl border bg-card">
      <p role="status" className="sr-only">
        {label}
      </p>
      <div className="flex gap-6 border-b px-3 py-2.5">
        <Skeleton className="h-3 w-20" />
        <Skeleton className="h-3 w-12" />
        <Skeleton className="hidden h-3 w-24 sm:block" />
      </div>
      {[0, 1].map((row) => (
        <div key={row} className="flex items-center gap-6 border-b px-3 py-3.5 last:border-b-0">
          <Skeleton className="h-4 w-40" />
          <Skeleton className="h-5 w-16" />
          <Skeleton className="hidden h-3.5 w-48 sm:block" />
        </div>
      ))}
    </div>
  );
}

interface FormErrors {
  name?: string;
  public_key?: string;
}

function AddKeyForm({
  onCancel,
  onAdded,
}: {
  onCancel: () => void;
  onAdded: (key: SshKey) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [name, setName] = useState("");
  const [line, setLine] = useState("");
  const [errors, setErrors] = useState<FormErrors>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  // The parser's own explanation of an ssh_key_invalid answer (Problem `detail`).
  const [detail, setDetail] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);

  useEffect(() => {
    headingRef.current?.focus();
  }, []);

  function focusField(field: keyof FormErrors) {
    document.getElementById(`${id}-${field}`)?.focus();
  }

  /** A pasted key brings its comment as the suggested name (D21 keeps only the name). */
  function suggestName(value: string) {
    if (name !== "") return;
    const { comment } = splitKeyLine(value);
    if (comment !== "") setName([...comment].slice(0, SSH_KEY_NAME_MAX).join(""));
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const trimmedName = name.trim();
    // One line: a trailing newline from a copied file is fine, a second key is not.
    const publicKey = line.trim();
    const found: FormErrors = {};
    if (trimmedName === "") {
      found.name = t`Give the key a name, for example the computer it belongs to.`;
    } else if ([...trimmedName].length > SSH_KEY_NAME_MAX || trimmedName.includes("\u0000")) {
      found.name = t`Use at most ${SSH_KEY_NAME_MAX} characters.`;
    }
    const format = keyFileFormat(publicKey);
    if (publicKey === "") {
      found.public_key = t`Paste the public key.`;
    } else if (format === "private") {
      // Checked before the line count: a private key spans many lines. It is never sent.
      found.public_key = t`This is a private key. Never share it: paste the public key instead (the content of the .pub file).`;
    } else if (format === "rfc4716") {
      found.public_key = t`This public key is in the SSH2 format. Convert it with ssh-keygen -i -f <file> and paste the resulting line.`;
    } else if (format === "pem") {
      found.public_key = t`This looks like a PEM file. Paste the public key in OpenSSH format instead (the content of the .pub file).`;
    } else if (/[\r\n]/.test(publicKey)) {
      found.public_key = t`Paste exactly one key. Add further keys one after the other.`;
    } else if (new TextEncoder().encode(publicKey).length > SSH_KEY_LINE_MAX_BYTES) {
      const max = formatBytes(SSH_KEY_LINE_MAX_BYTES, i18n.locale);
      found.public_key = t`The key is longer than ${max}. Check that you pasted the public key.`;
    } else if (!isKeyType(splitKeyLine(publicKey).type)) {
      found.public_key = t`The key must start with one of the supported types, for example ssh-ed25519. Options in front of the type are not accepted.`;
    }
    setErrors(found);
    setFailure(undefined);
    setDetail(undefined);
    const first = (["public_key", "name"] as const).find((field) => found[field] !== undefined);
    if (first !== undefined) return focusField(first);

    setPending(true);
    try {
      const key = await sudo.run(() => createKey({ name: trimmedName, public_key: publicKey }));
      await onAdded(key);
    } catch (error) {
      if (error instanceof ApiError && error.code === "ssh_key_invalid") {
        setErrors({
          public_key: t`The panel could not read the key. Check that it is a complete public key of a supported type; RSA keys need 2048 to 16384 bits.`,
        });
        setDetail(
          error.detail === undefined ? undefined : [...error.detail].slice(0, DETAIL_MAX).join(""),
        );
        focusField("public_key");
      } else if (error instanceof ApiError && error.code === "ssh_key_exists") {
        setErrors({ public_key: t`You have already added this key.` });
        focusField("public_key");
        // Another device may have changed the list meanwhile.
        void queryClient.invalidateQueries({ queryKey: sshKeysQueryOptions.queryKey });
      } else if (error instanceof ApiError && error.code === "ssh_key_limit_reached") {
        void queryClient.invalidateQueries({ queryKey: sshKeysQueryOptions.queryKey });
        setFailure(
          t`You have reached the limit of ${SSH_KEY_LIMIT} SSH keys. Remove a key you no longer use first.`,
        );
      } else if (error instanceof ApiError && error.code === "validation_failed") {
        const pointerErrors: FormErrors = {};
        for (const field of error.fieldErrors) {
          if (field.pointer === "/name") {
            pointerErrors.name = t`The panel did not accept the name.`;
          } else if (field.pointer === "/public_key") {
            pointerErrors.public_key = t`The panel did not accept the key.`;
          }
        }
        setErrors(pointerErrors);
        const field = (["public_key", "name"] as const).find(
          (name) => pointerErrors[name] !== undefined,
        );
        if (field !== undefined) focusField(field);
        else setFailure(changeFailureText(i18n, error));
      } else {
        setFailure(changeFailureText(i18n, error));
      }
    } finally {
      setPending(false);
    }
  }

  const described = (field: keyof FormErrors, hint = false) =>
    [
      hint ? `${id}-${field}-hint` : "",
      errors[field] !== undefined ? `${id}-${field}-error` : "",
      field === "public_key" && detail !== undefined ? `${id}-detail` : "",
    ]
      .filter(Boolean)
      .join(" ") || undefined;
  const errorText = (field: keyof FormErrors) =>
    errors[field] !== undefined && (
      <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    );

  return (
    <section
      aria-labelledby={`${id}-heading`}
      className="flex max-w-3xl min-w-0 flex-col gap-4 rounded-xl border bg-card p-4 sm:px-[1.4375rem] sm:py-5"
    >
      <h2
        id={`${id}-heading`}
        ref={headingRef}
        tabIndex={-1}
        className={cn("text-section", headingFocusClass)}
      >
        {t`Add an SSH key`}
      </h2>
      {failure !== undefined && (
        <Alert variant="destructive">
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription className="break-words">{failure}</AlertDescription>
        </Alert>
      )}
      <form
        noValidate
        onSubmit={(event) => void handleSubmit(event)}
        className="flex min-w-0 flex-col gap-5"
      >
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-public_key`}>{t`Public key`}</Label>
          <textarea
            id={`${id}-public_key`}
            name="public_key"
            rows={4}
            value={line}
            autoComplete="off"
            autoCapitalize="off"
            spellCheck={false}
            translate="no"
            placeholder="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA… user@laptop"
            className={cn(textareaClass, "font-mono break-all")}
            aria-invalid={errors.public_key !== undefined}
            aria-describedby={described("public_key", true)}
            onChange={(event) => setLine(event.currentTarget.value)}
            onBlur={(event) => suggestName(event.currentTarget.value)}
            onPaste={(event) => suggestName(event.clipboardData.getData("text"))}
          />
          <p id={`${id}-public_key-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>
              One line of an authorized_keys file or a .pub file. Supported: Ed25519, ECDSA (P-256,
              P-384, P-521), RSA with 2048 to 16384 bits and security keys (FIDO) with Ed25519 or
              ECDSA P-256. A comment at the end of the line is not kept.
            </Trans>
          </p>
          {errorText("public_key")}
          {detail !== undefined && (
            <p id={`${id}-detail`} className="text-sm break-words text-destructive">
              <Trans>Details from the panel:</Trans>{" "}
              <span translate="no" className="font-mono break-all">
                {detail}
              </span>
            </p>
          )}
        </div>
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-name`}>{t`Name`}</Label>
          <Input
            id={`${id}-name`}
            name="name"
            value={name}
            autoComplete="off"
            className="h-10"
            aria-invalid={errors.name !== undefined}
            aria-describedby={described("name", true)}
            onChange={(event) => setName(event.currentTarget.value)}
          />
          <p id={`${id}-name-hint`} className="text-sm break-words text-muted-foreground">
            <Trans>At most 64 characters. Shown in this list only.</Trans>
          </p>
          {errorText("name")}
        </div>
        <div className="flex flex-wrap gap-2">
          <Button type="submit" aria-busy={pending} disabled={pending}>
            {pending ? t`Adding…` : t`Add key`}
          </Button>
          <Button
            type="button"
            variant="outline"
            onClick={() => {
              // Like ConfirmDialog: the form stays while the request runs, and so does its error.
              if (!pending) onCancel();
            }}
          >
            <Trans>Cancel</Trans>
          </Button>
        </div>
      </form>
    </section>
  );
}

/** Why password SFTP never works for this account, whatever the switch says. */
type PasswordBlock = "second_factor" | "no_password" | undefined;

/**
 * Password SFTP is refused for an account with a second factor (SPEC-0003 D33,
 * SPEC-0009 D42: the panel's `HasSecondFactor`, i.e. any factor kind in
 * `MfaStatus.factors`) and impossible without a password (`has_password`, D88).
 */
export function passwordBlock(
  account: Pick<Account, "has_password">,
  mfa: Pick<MfaStatus, "factors">,
): PasswordBlock {
  if (mfa.factors.length > 0) return "second_factor";
  if (!account.has_password) return "no_password";
  return undefined;
}

/**
 * D23: password SFTP on or off. The switch saves at once (no sudo); a failure
 * keeps the old value and says why. It stays focusable while saving (M1):
 * `aria-disabled` instead of `disabled`, the handler ignores a second change.
 */
function SftpLoginSection({
  keyCount,
  onAddKey,
}: {
  keyCount: number | undefined;
  /** Opens the add form; undefined while the keys are unknown or the limit is reached. */
  onAddKey: (() => void) | undefined;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const account = useQuery(accountQueryOptions);
  const mfa = useQuery(mfaStatusQueryOptions);
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const both = {
    isPending: account.isPending || mfa.isPending,
    isError: account.isError || mfa.isError,
    error: account.error ?? mfa.error,
    data:
      account.data !== undefined && mfa.data !== undefined
        ? { account: account.data, mfa: mfa.data }
        : undefined,
    refetch: () => Promise.all([account.refetch(), mfa.refetch()]),
  };

  async function change(passwordLogin: boolean, block: PasswordBlock) {
    if (pending) return;
    setPending(true);
    setFailure(undefined);
    setNotice(undefined);
    try {
      const sftp = await unwrap(
        api.PATCH("/api/client/account/sftp", { body: { password_login: passwordLogin } }),
      );
      queryClient.setQueryData<Account>(accountQueryKey, (old) =>
        old === undefined ? old : { ...old, sftp },
      );
      setNotice(
        block !== undefined
          ? t`The setting is saved. SFTP still accepts only your SSH keys.`
          : sftp.password_login
            ? t`SFTP accepts your password and your SSH keys again.`
            : t`SFTP now accepts only your SSH keys.`,
      );
    } catch (error) {
      setFailure(failureText(i18n, error, t`The SFTP setting could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  const addKeyButton = onAddKey !== undefined && (
    <Button className="self-start" onClick={onAddKey}>
      <PlusIcon aria-hidden="true" />
      <Trans>Add SSH key</Trans>
    </Button>
  );

  return (
    <SectionCard
      title={t`SFTP sign-in`}
      description={
        <Trans>
          Choose how you sign in to SFTP. Without the password, only your SSH keys work: a stolen or
          guessed password then gives no access to your server files.
        </Trans>
      }
    >
      <QueryFrame
        query={both}
        loadingLabel={t`Loading the SFTP setting…`}
        errorTitle={t`The SFTP setting could not be loaded`}
      >
        {(data) => {
          const passwordLogin = data.account.sftp.password_login;
          const block = passwordBlock(data.account, data.mfa);
          const noKey = keyCount === 0;
          return (
            <div className="flex min-w-0 flex-col gap-3">
              {block !== undefined && (
                <Alert>
                  <CircleAlertIcon aria-hidden="true" />
                  <AlertTitle className="break-words">
                    {t`SFTP works only with SSH keys for your account`}
                  </AlertTitle>
                  <AlertDescription className="flex flex-col items-start gap-3 break-words">
                    <p>
                      {block === "second_factor" ? (
                        <Trans>
                          Your account has a second factor, so SFTP never accepts your password. The
                          switch below has no effect while the second factor is set up.
                        </Trans>
                      ) : (
                        <Trans>
                          Your account has no password, so SFTP cannot use one. The switch below has
                          no effect until you set a password.
                        </Trans>
                      )}
                    </p>
                    {noKey && (
                      <>
                        <p className="font-medium">
                          <Trans>Add an SSH key to use SFTP.</Trans>
                        </p>
                        {addKeyButton}
                      </>
                    )}
                  </AlertDescription>
                </Alert>
              )}
              <div className="flex min-w-0 items-start justify-between gap-4 rounded-lg border bg-subtle px-3.5 py-3">
                <div className="flex min-w-0 flex-col gap-1">
                  <Label htmlFor={`${id}-password`} className="leading-snug break-words">
                    <Trans>Allow sign-in with my password</Trans>
                  </Label>
                  <p
                    id={`${id}-password-hint`}
                    className="text-sm break-words text-muted-foreground"
                  >
                    {block !== undefined ? (
                      <Trans>No effect for your account: SFTP accepts only your SSH keys.</Trans>
                    ) : passwordLogin ? (
                      <Trans>On: SFTP accepts your account password and your SSH keys.</Trans>
                    ) : (
                      <Trans>Off: SFTP accepts only your SSH keys (key-only mode).</Trans>
                    )}
                  </p>
                </div>
                <SettingsSwitch
                  id={`${id}-password`}
                  className={cn("mt-0.5", pending && "cursor-progress")}
                  checked={passwordLogin}
                  aria-disabled={pending}
                  aria-busy={pending}
                  aria-describedby={`${id}-password-hint`}
                  onChange={(event) => {
                    // While saving, the switch keeps focus but ignores changes.
                    if (pending) return;
                    void change(event.currentTarget.checked, block);
                  }}
                />
              </div>
              {block === undefined && !passwordLogin && noKey && (
                <Alert>
                  <CircleAlertIcon aria-hidden="true" />
                  <AlertTitle className="break-words">{t`You cannot sign in to SFTP`}</AlertTitle>
                  <AlertDescription className="flex flex-col items-start gap-3 break-words">
                    <p>
                      <Trans>
                        Password sign-in is off and you have no SSH key. Add a key or allow the
                        password again.
                      </Trans>
                    </p>
                    {addKeyButton}
                  </AlertDescription>
                </Alert>
              )}
              {failure !== undefined && (
                <p role="alert" className="text-sm break-words text-destructive">
                  {failure}
                </p>
              )}
              <p role="status" className="text-sm break-words empty:sr-only">
                {notice ?? ""}
              </p>
            </div>
          );
        }}
      </QueryFrame>
    </SectionCard>
  );
}
