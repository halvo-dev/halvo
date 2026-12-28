// TASK-0594: the sign-in providers linked to another user, and taking one of the
// links away (`admin.users.identity_unlink`, sudo). Unlike the key lists the
// reading is not recorded, so the list is simply there. The panel says neither
// whether a provider is turned on nor whether the user has a passkey: only it
// knows which link is the last way to sign in (409 identity_last_login_method).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import {
  EmptyNote,
  ListTime,
  QueryFrame,
  SectionCard,
  SectionRow,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { useProviderKindLabel } from "@/features/account/identities-section";
import type { UserAccess } from "@/features/admin-users/user-access";
import { removeCredential, SignedOut, useFocusAfterClose } from "@/features/admin-users/user-keys";
import { type AdminUser, userIdentitiesQueryOptions } from "@/features/admin-users/user-queries";
import { ActionStatus } from "@/features/admin-users/user-ui";
import { useRemovalFocus } from "@/lib/action-focus";
import { api, isApiError, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

type LinkedAccount = Schemas["AdminUserIdentity"];

export function LinkedAccountsSection({
  target,
  access,
}: {
  target: AdminUser;
  access: UserAccess;
}) {
  const { t } = useLingui();
  if (!access.unlinkIdentity) return null;
  return (
    <SectionCard
      title={t`Linked accounts`}
      description={<Trans>Accounts of other services this user can sign in with.</Trans>}
    >
      <LinkedAccounts target={target} maySetPassword={access.manage} />
    </SectionCard>
  );
}

function LinkedAccounts({
  target,
  maySetPassword,
}: {
  target: AdminUser;
  maySetPassword: boolean;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const kindLabel = useProviderKindLabel();
  const options = userIdentitiesQueryOptions(target.id);
  const query = useQuery(options);
  const [asked, setAsked] = useState<LinkedAccount | undefined>(undefined);
  const [open, setOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const noticeRef = useRef<HTMLDivElement>(null);
  const removal = useRemovalFocus(noticeRef);
  useFocusAfterClose(open, removal.finalFocus, noticeRef);
  const { username } = target;
  const others = (query.data?.data.length ?? 1) - 1;
  const provider = asked?.idp_name ?? "";

  async function unlink() {
    if (asked === undefined) return;
    const result = await removeCredential(() =>
      unwrap(
        api.DELETE("/api/application/users/{user_id}/identities/{idp_id}", {
          params: { path: { user_id: target.id, idp_id: asked.idp_id } },
        }),
      ),
    );
    removal.removed(asked.id);
    // An answer from before the change must not bring the link back.
    await queryClient.cancelQueries({ queryKey: options.queryKey, exact: true });
    queryClient.setQueryData(options.queryKey, (data) =>
      data === undefined
        ? data
        : { ...data, data: data.data.filter((entry) => entry.id !== asked.id) },
    );
    setNotice(
      result === "gone"
        ? t`${provider} was already unlinked from ${username}.`
        : t`${provider} was unlinked. ${username} was signed out everywhere.`,
    );
  }

  function refusal(error: unknown): string {
    if (!isApiError(error, "identity_last_login_method")) {
      return failureText(i18n, error, t`The account could not be unlinked. Try again.`);
    }
    return maySetPassword
      ? t`This is the last way ${username} can sign in. First set a password for them under Account, or let them add a passkey or another linked account.`
      : t`This is the last way ${username} can sign in. They need a password, a passkey or another linked account first.`;
  }

  return (
    <>
      {isApiError(query.error, "target_not_dominated") ? (
        <EmptyNote>
          <Trans>
            Only an admin with at least the same rights can see and unlink the linked accounts of
            this user.
          </Trans>
        </EmptyNote>
      ) : (
        <QueryFrame
          query={query}
          loadingLabel={t`Loading linked accounts…`}
          errorTitle={t`The linked accounts could not be loaded`}
        >
          {({ data: list }) =>
            list.length === 0 ? (
              <EmptyNote>
                <Trans>No external account is linked.</Trans>
              </EmptyNote>
            ) : (
              <ul
                aria-label={t`Linked accounts of ${username}`}
                className="flex min-w-0 flex-col divide-y"
              >
                {list.map((entry) => (
                  <SectionRow
                    key={entry.id}
                    actions={
                      <Button
                        variant="destructive"
                        size="sm"
                        aria-label={t`Unlink ${entry.idp_name}`}
                        {...removal.control(entry.id)}
                        onClick={() => {
                          setAsked(entry);
                          setOpen(true);
                        }}
                      >
                        <Trans>Unlink</Trans>
                      </Button>
                    }
                  >
                    <span className="min-w-0 font-medium break-words">{entry.idp_name}</span>
                    <span className="text-sm break-words text-muted-foreground">
                      {kindLabel(entry.kind) !== entry.idp_name && `${kindLabel(entry.kind)} · `}
                      <Trans>
                        Linked <ListTime at={entry.created_at} />
                      </Trans>
                    </span>
                  </SectionRow>
                ))}
              </ul>
            )
          }
        </QueryFrame>
      )}
      <div ref={noticeRef} tabIndex={-1} className="outline-none">
        <ActionStatus>{notice}</ActionStatus>
      </div>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t`Unlink ${provider} from ${username}?`}
        description={
          <>
            <p>
              <Trans>
                {username} can no longer sign in with {provider}, but can link it again in their own
                account.
              </Trans>
            </p>
            <SignedOut name={username} />
            <p>
              <Plural
                value={others}
                _0="It is the only linked account of this user."
                one="# other linked account stays."
                other="# other linked accounts stay."
              />
            </p>
            {others === 0 && !target.has_password && (
              <p>
                <Trans>
                  {username} has no password. Without a passkey the panel refuses this, because no
                  way to sign in would be left.
                </Trans>
              </p>
            )}
          </>
        }
        confirmLabel={t`Unlink`}
        pendingLabel={t`Unlinking…`}
        finalFocus={removal.finalFocus}
        failureText={refusal}
        onConfirm={unlink}
      />
    </>
  );
}
