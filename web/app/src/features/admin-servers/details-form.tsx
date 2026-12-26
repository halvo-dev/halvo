// Admin details (SPEC-0005 D24, AC-33): name, description, external ID and the
// owner picked from the user directory (D23). An owner change ends every
// session of the server (D19), which the form says before saving.
// TASK-0321: the same form edits a server from the admin list, inside a side
// sheet (`surface="sheet"`): same fields, checks, save and status; the sheet
// asks before it drops unsaved changes (patterns.md "Edit flow").
import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  SideSheetBody,
  SideSheetClose,
  SideSheetFooter,
  useSheetDirty,
} from "@/components/ui/side-sheet";
import {
  AdminServerSaveRow,
  useSectionDirty,
} from "@/features/admin-servers/admin-server-sections";
import { OwnerPicker, ownerTypedButNotPicked } from "@/features/admin-servers/owner-picker";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { textareaClass } from "@/features/eggs/form-fields";
import { checkDetails, useDetailsErrorText } from "@/features/settings/details-rules";
import { type AdminServer, ApiError, api, unwrap } from "@/lib/api";
import { failureText, pointerErrors } from "@/lib/form-errors";

export const EXTERNAL_ID_PATTERN = /^[A-Za-z0-9._:-]{1,64}$/;

export function DetailsForm({
  admin,
  onChanged,
  surface,
  header,
  fields: fieldsProp,
}: {
  admin: AdminServer;
  onChanged: () => Promise<void>;
  /** "sheet": the body and footer of a `SideSheetContent` (the admin list's Edit). */
  surface?: "section" | "sheet";
  /** The sheet's header (`SideSheetHeader`), inside the form. */
  header?: ReactNode;
  /**
   * TASK-0435: "ownership" leaves out name and description where the owner's
   * own form already edits them (the merged server page's settings tab).
   */
  fields?: "all" | "ownership";
}) {
  const ownershipOnly = (fieldsProp ?? "all") === "ownership";
  const { t, i18n } = useLingui();
  const formId = useId();
  const detailsText = useDetailsErrorText();
  const server = admin.server;
  const [name, setName] = useState(server.name);
  const [description, setDescription] = useState(server.description ?? "");
  const [externalId, setExternalId] = useState(admin.external_id ?? "");
  const [owner, setOwner] = useState<{ id: string; label: string } | undefined>(undefined);
  const [errors, setErrors] = useState<Map<string, string>>(new Map());
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const refs = {
    "/name": useRef<HTMLInputElement>(null),
    "/description": useRef<HTMLTextAreaElement>(null),
    "/external_id": useRef<HTMLInputElement>(null),
    "/owner_id": useRef<HTMLInputElement>(null),
  };

  function errorText(pointer: string, conflict = false): string | undefined {
    switch (pointer) {
      case "/external_id":
        return conflict
          ? t`Another server already uses this external ID.`
          : t`Use 1 to 64 letters, digits, dots, underscores, colons or hyphens, or leave it empty.`;
      case "/owner_id":
        return t`Choose an existing user as the owner.`;
      default:
        return detailsText(pointer);
    }
  }

  function focusFirst(found: ReadonlyMap<string, string>) {
    for (const pointer of ["/name", "/description", "/external_id", "/owner_id"] as const) {
      if (found.has(pointer)) {
        refs[pointer].current?.focus();
        return;
      }
    }
  }

  // TASK-0435 review B1: the ownership-only form never sends (or checks) the
  // name and description it does not show; the owner's form edits them, and
  // this form's copy of them may be older than that save.
  const body = {
    ...(!ownershipOnly && name !== server.name ? { name } : {}),
    ...(!ownershipOnly && description !== (server.description ?? "") ? { description } : {}),
    ...(externalId !== (admin.external_id ?? "")
      ? { external_id: externalId === "" ? null : externalId }
      : {}),
    ...(owner !== undefined && owner.id !== server.owner_id ? { owner_id: owner.id } : {}),
  };
  const dirty = Object.keys(body).length > 0;
  // TASK-0333: while a save runs (and the saved server reloads after it), the
  // fields still differ from the old copy, but nothing is unsaved: closing then
  // must not ask to discard the changes.
  useSectionDirty(dirty && !pending);
  useSheetDirty(dirty && !pending);
  const sheet = (surface ?? "section") === "sheet";

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    setStatus("");
    setFormError(undefined);
    const local = new Map<string, string>();
    if (!ownershipOnly) {
      for (const pointer of checkDetails(name, description))
        local.set(pointer, errorText(pointer) ?? "");
    }
    if (externalId !== "" && !EXTERNAL_ID_PATTERN.test(externalId)) {
      local.set("/external_id", errorText("/external_id") ?? "");
    }
    if (ownerTypedButNotPicked(new FormData(event.currentTarget), owner)) {
      local.set("/owner_id", t`Pick a user from the list, or clear the search.`);
    }
    setErrors(local);
    if (local.size > 0) {
      focusFirst(local);
      return;
    }
    if (!dirty) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      await unwrap(
        api.PATCH("/api/application/servers/{server_id}/details", {
          params: { path: { server_id: server.id } },
          body,
        }),
      );
      setStatus(t`Details saved.`);
      setOwner(undefined);
      await onChanged();
    } catch (error) {
      const conflict = error instanceof ApiError && error.code === "conflict";
      const mapped = pointerErrors(error, (pointer) => errorText(pointer, conflict));
      if (conflict && mapped.errors.size === 0 && "external_id" in body) {
        mapped.errors.set("/external_id", errorText("/external_id", true) ?? "");
      }
      setErrors(mapped.errors);
      focusFirst(mapped.errors);
      if (mapped.errors.size === 0 || mapped.unmapped) {
        setFormError(failureText(i18n, error, t`The details could not be saved. Try again.`));
      }
    } finally {
      setPending(false);
    }
  }

  const field = (pointer: string) => ({
    id: `${formId}${pointer.replace("/", "-")}`,
    "aria-invalid": errors.has(pointer),
    "aria-describedby": errors.has(pointer)
      ? `${formId}${pointer.replace("/", "-")}-error`
      : undefined,
  });
  const fieldError = (pointer: string) =>
    errors.has(pointer) ? (
      <p
        id={`${formId}${pointer.replace("/", "-")}-error`}
        className="text-sm break-words text-destructive"
      >
        {errors.get(pointer)}
      </p>
    ) : null;

  const nameField = (
    <div className="flex flex-col gap-2">
      <Label htmlFor={`${formId}-name`}>{t`Name`}</Label>
      <Input
        ref={refs["/name"]}
        {...field("/name")}
        value={name}
        onChange={(event) => setName(event.currentTarget.value)}
        maxLength={64}
        autoComplete="off"
        className="h-10"
      />
      {fieldError("/name")}
    </div>
  );
  const fields = (
    <>
      {!ownershipOnly && nameField}
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${formId}-external_id`}>{t`External ID`}</Label>
        <Input
          ref={refs["/external_id"]}
          {...field("/external_id")}
          value={externalId}
          onChange={(event) => setExternalId(event.currentTarget.value)}
          maxLength={64}
          autoComplete="off"
          spellCheck={false}
          className="h-10 font-mono"
        />
        <p className="text-sm text-muted-foreground">
          <Trans>For billing systems; unique across servers. Leave it empty for none.</Trans>
        </p>
        {fieldError("/external_id")}
      </div>
      {!ownershipOnly && (
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${formId}-description`}>{t`Description`}</Label>
          <textarea
            ref={refs["/description"]}
            {...field("/description")}
            value={description}
            rows={3}
            onChange={(event) => setDescription(event.currentTarget.value)}
            className={textareaClass}
          />
          {fieldError("/description")}
        </div>
      )}
      <OwnerPicker
        // The saved owner ends the search that led to them.
        key={server.owner_id}
        inputRef={refs["/owner_id"]}
        inputId={`${formId}-owner_id`}
        legend={t`Owner`}
        status={
          owner !== undefined ? (
            <Trans>New owner: {owner.label}. Saving ends every open session of this server.</Trans>
          ) : sheet ? (
            <Trans>Search for another user to change the owner.</Trans>
          ) : (
            <Trans>
              “Placement and ownership” names the current owner. Search for another user to change
              it.
            </Trans>
          )
        }
        currentOwnerId={server.owner_id}
        chosen={owner}
        onChoose={setOwner}
        error={errors.get("/owner_id")}
        errorId={`${formId}-owner_id-error`}
      />
      {formError !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive xl:col-span-2">
          {formError}
        </p>
      )}
    </>
  );
  const save = (
    // On the page the button is the primary one only while there is something to save.
    <Button
      type="submit"
      variant={sheet || dirty ? "default" : "outline"}
      aria-disabled={pending}
      aria-busy={pending}
    >
      {pending ? <Trans>Saving…</Trans> : <Trans>Save details</Trans>}
    </Button>
  );
  const statusLine = (
    <p role="status" className="text-sm empty:sr-only">
      {status}
    </p>
  );

  if (sheet) {
    return (
      <form
        className="flex min-h-0 min-w-0 flex-1 flex-col"
        onSubmit={(event) => void submit(event)}
        noValidate
      >
        {header}
        <SideSheetBody>{fields}</SideSheetBody>
        <SideSheetFooter className="sm:items-center">
          <div className="min-w-0 sm:mr-auto">{statusLine}</div>
          <SideSheetClose render={<Button type="button" variant="outline" />}>
            <Trans>Cancel</Trans>
          </SideSheetClose>
          {save}
        </SideSheetFooter>
      </form>
    );
  }
  return (
    <PreviewSection
      title={ownershipOnly ? t`Owner and external ID` : t`Details`}
      className="overflow-visible"
    >
      <form
        className="grid min-w-0 gap-4 xl:grid-cols-2 xl:gap-x-8"
        onSubmit={(event) => void submit(event)}
        noValidate
      >
        {fields}
        <AdminServerSaveRow dirty={dirty} className="xl:col-span-2">
          {save}
          {statusLine}
        </AdminServerSaveRow>
      </form>
    </PreviewSection>
  );
}
