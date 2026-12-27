// The user picker of the admin area over the user directory (SPEC-0005 D23).
import { useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { USER_QUERY_MIN, userDirectoryQueryOptions } from "@/features/admin-servers/admin-queries";
import type { UserDirectoryEntry } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { keepEnterFromSubmitting } from "@/lib/keyboard";

export interface PickedUser {
  id: string;
  /** "username <email>", plain text. */
  label: string;
}

/** The search box in the form data: text without a picked user is not an owner. */
const OWNER_SEARCH_FIELD = "owner_search";

/** True when a name was typed but nobody was picked, so the form must not go on without a word. */
export function ownerTypedButNotPicked(form: FormData, owner: PickedUser | undefined): boolean {
  return owner === undefined && String(form.get(OWNER_SEARCH_FIELD) ?? "").trim() !== "";
}

/**
 * The owner picker over the user directory (D23): a search box and a list of
 * matches. Used by the admin details form, the owned servers of the user page
 * and the owner filter of /admin/servers (audit J-13).
 */
export function OwnerPicker({
  inputRef,
  inputId,
  legend,
  status,
  currentOwnerId,
  chosen,
  onChoose,
  error,
  errorId,
}: {
  inputRef?: RefObject<HTMLInputElement | null>;
  inputId: string;
  legend: string;
  /** What is chosen or current, shown under the search box. */
  status?: ReactNode;
  /** The present owner: listed, but it cannot be picked. */
  currentOwnerId: string | undefined;
  chosen: PickedUser | undefined;
  onChoose: (owner: PickedUser | undefined) => void;
  error?: string | undefined;
  errorId?: string;
}) {
  const { t, i18n } = useLingui();
  const [search, setSearch] = useState("");
  const trimmed = search.trim();
  const query = useQuery(userDirectoryQueryOptions(trimmed));
  const resultsId = `${inputId}-results`;
  const label = (user: UserDirectoryEntry) => `${user.username} <${user.email}>`;

  return (
    <fieldset className="flex min-w-0 flex-col gap-2">
      <legend className="mb-2 text-sm leading-none font-medium">{legend}</legend>
      {/* The legend names the field for the eye; the box says what to type. */}
      <Label htmlFor={inputId} className="sr-only">
        {t`Find a user by name or email`}
      </Label>
      <Input
        ref={inputRef}
        id={inputId}
        name={OWNER_SEARCH_FIELD}
        type="search"
        value={search}
        onChange={(event) => setSearch(event.currentTarget.value)}
        onKeyDown={keepEnterFromSubmitting}
        placeholder={t`Name or email`}
        autoComplete="off"
        spellCheck={false}
        className="h-10"
        aria-controls={resultsId}
        aria-invalid={error !== undefined}
        aria-describedby={error !== undefined && errorId !== undefined ? errorId : undefined}
      />
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      {status !== undefined && (
        <p className="text-sm wrap-anywhere text-muted-foreground">{status}</p>
      )}
      <div id={resultsId} className="flex flex-col gap-1 empty:hidden">
        {trimmed.length < USER_QUERY_MIN ? (
          (trimmed !== "" || status === undefined) && (
            <p className="text-sm text-muted-foreground">{t`Type at least two characters.`}</p>
          )
        ) : query.isPending ? (
          <p role="status" className="text-sm text-muted-foreground">
            {t`Searching…`}
          </p>
        ) : query.isError ? (
          <p className="text-sm text-destructive">
            {failureText(i18n, query.error, t`Users could not be loaded.`)}
          </p>
        ) : query.data.data.length === 0 ? (
          <p role="status" className="text-sm text-muted-foreground">
            {t`No user matches.`}
          </p>
        ) : (
          <ul className="flex flex-col gap-1" aria-label={t`Matching users`}>
            {query.data.data.map((user) => {
              const isCurrent = user.id === currentOwnerId;
              const isChosen = chosen?.id === user.id;
              return (
                <li key={user.id} className="flex flex-wrap items-center gap-2">
                  <Button
                    size="wrap"
                    type="button"
                    variant={isChosen ? "default" : "outline"}
                    className="max-w-full justify-start text-start"
                    disabled={isCurrent}
                    aria-pressed={isChosen}
                    onClick={() =>
                      onChoose(isChosen ? undefined : { id: user.id, label: label(user) })
                    }
                  >
                    <span className="min-w-0 break-all">{label(user)}</span>
                  </Button>
                  {isCurrent && (
                    <span className="text-sm text-muted-foreground">{t`current owner`}</span>
                  )}
                  {user.setup_pending && (
                    <span className="text-sm text-muted-foreground">{t`no password yet`}</span>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </fieldset>
  );
}
