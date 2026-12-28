// TASK-0594: the API and SSH keys of another user. Reading a list is recorded in
// the activity log, so a list is asked for only when somebody opens it, and never
// again by itself. Removing a key signs the user out everywhere (the panel cannot
// tell which session came from which key); the confirmation says so and what stays.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import {
  type InfiniteData,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { RotateCwIcon } from "lucide-react";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { LoadMoreButton } from "@/components/ui/load-more";
import {
  Badge,
  EmptyNote,
  FullTime,
  ListTime,
  QueryFrame,
  SectionCard,
  SectionRow,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { Disclosure, Mono } from "@/features/admin/admin-ui";
import type { UserAccess } from "@/features/admin-users/user-access";
import {
  type AdminUser,
  userApiKeysQueryOptions,
  userSshKeysQueryOptions,
} from "@/features/admin-users/user-queries";
import { ActionStatus } from "@/features/admin-users/user-ui";
import { type FocusTarget, useRemovalFocus } from "@/lib/action-focus";
import { api, isApiError, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";

type ApiKey = Schemas["AdminUserApiKey"];
type ApiKeyPage = Schemas["AdminUserApiKeyList"];
type SshKey = Schemas["SshKey"];

export function UserKeysSection({ target, access }: { target: AdminUser; access: UserAccess }) {
  const { t } = useLingui();
  if (!access.readApiKeys && !access.readSshKeys) return null;
  return (
    <SectionCard
      title={t`API and SSH keys`}
      description={
        <Trans>
          The keys themselves are never shown. Opening or refreshing a list is recorded in the
          activity log.
        </Trans>
      }
    >
      <div className="flex min-w-0 flex-col gap-2">
        {access.readApiKeys && (
          <OnDemand label={t`Show API keys`}>
            <ApiKeys target={target} mayDelete={access.deleteApiKeys} />
          </OnDemand>
        )}
        {access.readSshKeys && (
          <OnDemand label={t`Show SSH keys`}>
            <SshKeys target={target} mayDelete={access.deleteSshKeys} />
          </OnDemand>
        )}
      </div>
    </SectionCard>
  );
}

/** Content that is loaded when the line is opened for the first time. */
function OnDemand({ label, children }: { label: string; children: ReactNode }) {
  const [opened, setOpened] = useState(false);
  return (
    <Disclosure
      label={label}
      onToggle={(event) => {
        if (event.currentTarget.open) setOpened(true);
      }}
    >
      {opened && <div className="flex min-w-0 flex-col gap-3 pt-2 pb-3">{children}</div>}
    </Disclosure>
  );
}

/**
 * After the sudo prompt the question is shown again. An answer that comes at once
 * closes it before it had the focus, and then it does not give any back: the
 * focus would stay on the page's body.
 */
export function useFocusAfterClose(open: boolean, target: FocusTarget, fallback: FocusTarget) {
  const wasOpen = useRef(open);
  useEffect(() => {
    if (wasOpen.current && !open && document.activeElement === document.body) {
      (target.current ?? fallback.current)?.focus();
    }
    wasOpen.current = open;
  });
}

/** Runs a removal; what is already gone counts as removed. */
export async function removeCredential(
  request: () => Promise<unknown>,
): Promise<"removed" | "gone"> {
  return attempt(
    async () => {
      await request();
      return "removed" as const;
    },
    {
      onError: (error) => {
        if (isApiError(error, "not_found")) return "gone" as const;
        throw error;
      },
    },
  );
}

/** What every removal of a key or a linked account means for the user. */
export function SignedOut({ name }: { name: string }) {
  return (
    <p>
      <Trans>
        {name} is signed out everywhere at once: every session ends, also open consoles, file
        transfers and SFTP connections.
      </Trans>
    </p>
  );
}

/**
 * Asks for an opened list again. Only a click does: every reading is recorded in
 * the activity log.
 */
function RefreshKeys({
  label,
  query,
}: {
  label: string;
  query: { data: unknown; isRefetching: boolean; refetch: () => Promise<unknown> };
}) {
  if (query.data === undefined) return null;
  return (
    <Button
      variant="ghost"
      size="sm"
      className="self-start"
      aria-label={label}
      aria-busy={query.isRefetching}
      aria-disabled={query.isRefetching}
      onClick={() => {
        if (!query.isRefetching) void query.refetch();
      }}
    >
      <RotateCwIcon aria-hidden="true" />
      {query.isRefetching ? <Trans>Refreshing…</Trans> : <Trans>Refresh</Trans>}
    </Button>
  );
}

/** The list, or who may see it: trying again would not help. */
function KeysFrame<T>({
  query,
  children,
  ...labels
}: {
  query: Parameters<typeof QueryFrame<T>>[0]["query"];
  loadingLabel: string;
  errorTitle: string;
  children: (data: T) => ReactNode;
}) {
  if (isApiError(query.error, "target_not_dominated")) {
    return (
      <EmptyNote>
        <Trans>Only an admin with at least the same rights can see the keys of this user.</Trans>
      </EmptyNote>
    );
  }
  return (
    <QueryFrame query={query} {...labels}>
      {children}
    </QueryFrame>
  );
}

function ApiKeys({ target, mayDelete }: { target: AdminUser; mayDelete: boolean }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const options = userApiKeysQueryOptions(target.id);
  const query = useInfiniteQuery(options);
  const [asked, setAsked] = useState<ApiKey | undefined>(undefined);
  const [open, setOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const noticeRef = useRef<HTMLDivElement>(null);
  const removal = useRemovalFocus(noticeRef);
  useFocusAfterClose(open, removal.finalFocus, noticeRef);
  const nameOf = (key: ApiKey) => (key.description === "" ? t`(no description)` : key.description);
  const keys = query.data?.pages.flatMap((page) => page.data);
  const others = (keys?.length ?? 1) - 1;
  const askedName = asked === undefined ? "" : nameOf(asked);

  async function remove() {
    if (asked === undefined) return;
    const result = await removeCredential(() =>
      unwrap(
        api.DELETE("/api/application/users/{user_id}/api-keys/{key_id}", {
          params: { path: { user_id: target.id, key_id: asked.id } },
        }),
      ),
    );
    removal.removed(asked.id);
    // Not read again: every read of the list is recorded.
    await queryClient.cancelQueries({ queryKey: options.queryKey, exact: true });
    queryClient.setQueryData(options.queryKey, (data: InfiniteData<ApiKeyPage> | undefined) =>
      data === undefined
        ? data
        : {
            ...data,
            pages: data.pages.map((page) => ({
              ...page,
              data: page.data.filter((key) => key.id !== asked.id),
            })),
          },
    );
    setNotice(
      result === "gone"
        ? t`The API key “${askedName}” was already gone.`
        : t`The API key “${askedName}” was deleted. ${target.username} was signed out everywhere.`,
    );
  }

  return (
    <>
      <RefreshKeys label={t`Refresh the API keys`} query={query} />
      <KeysFrame
        query={{ ...query, data: keys }}
        loadingLabel={t`Loading API keys…`}
        errorTitle={t`The API keys could not be loaded`}
      >
        {(list) =>
          list.length === 0 && !query.hasNextPage ? (
            <EmptyNote>{t`${target.username} has no API key.`}</EmptyNote>
          ) : (
            <ul
              aria-label={t`API keys of ${target.username}`}
              className="flex min-w-0 flex-col divide-y"
            >
              {list.map((key) => (
                <SectionRow
                  key={key.id}
                  actions={
                    mayDelete && (
                      <Button
                        variant="destructive"
                        size="sm"
                        aria-label={t`Delete API key ${nameOf(key)}`}
                        {...removal.control(key.id)}
                        onClick={() => {
                          setAsked(key);
                          setOpen(true);
                        }}
                      >
                        <Trans>Delete</Trans>
                      </Button>
                    )
                  }
                >
                  <span className="flex min-w-0 flex-wrap items-center gap-2">
                    <span className="min-w-0 font-medium break-words">{nameOf(key)}</span>
                    {key.kind === "application" && <Badge>{t`Application key`}</Badge>}
                    {key.expires_at !== null && Date.parse(key.expires_at) <= Date.now() && (
                      <Badge tone="danger">{t`Expired`}</Badge>
                    )}
                  </span>
                  <span className="text-sm break-words text-muted-foreground">
                    <Trans>
                      Created <ListTime at={key.created_at} />
                    </Trans>
                    {" · "}
                    {key.last_used_at === null ? (
                      t`never used`
                    ) : (
                      <Trans>
                        last used <ListTime at={key.last_used_at} />
                      </Trans>
                    )}
                    {" · "}
                    {key.expires_at === null ? (
                      t`does not expire`
                    ) : (
                      <Trans>
                        expires <FullTime at={key.expires_at} />
                      </Trans>
                    )}
                  </span>
                </SectionRow>
              ))}
            </ul>
          )
        }
      </KeysFrame>
      {query.hasNextPage && (
        <LoadMoreButton pending={query.isFetchingNextPage} onLoad={query.fetchNextPage}>
          <Trans>Load more keys</Trans>
        </LoadMoreButton>
      )}
      <div ref={noticeRef} tabIndex={-1} className="outline-none">
        <ActionStatus>{notice}</ActionStatus>
      </div>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t`Delete the API key “${askedName}” of ${target.username}?`}
        description={
          <>
            <p>
              {asked?.kind === "application" ? (
                <Trans>
                  This is an application key. Scripts and integrations that use it lose their access
                  at once.
                </Trans>
              ) : (
                <Trans>Scripts and apps that use it lose their access at once.</Trans>
              )}
            </p>
            <SignedOut name={target.username} />
            <p>
              {query.hasNextPage ? (
                <Trans>The other API keys stay.</Trans>
              ) : (
                <Plural
                  value={others}
                  _0="It is the last API key of this user."
                  one="# other API key stays."
                  other="# other API keys stay."
                />
              )}
            </p>
          </>
        }
        confirmLabel={t`Delete key`}
        pendingLabel={t`Deleting…`}
        finalFocus={removal.finalFocus}
        onConfirm={remove}
      />
    </>
  );
}

function SshKeys({ target, mayDelete }: { target: AdminUser; mayDelete: boolean }) {
  const { t } = useLingui();
  const queryClient = useQueryClient();
  const options = userSshKeysQueryOptions(target.id);
  const query = useQuery(options);
  const [asked, setAsked] = useState<SshKey | undefined>(undefined);
  const [open, setOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const noticeRef = useRef<HTMLDivElement>(null);
  const removal = useRemovalFocus(noticeRef);
  useFocusAfterClose(open, removal.finalFocus, noticeRef);
  const others = (query.data?.data.length ?? 1) - 1;
  const askedName = asked?.name ?? "";

  async function remove() {
    if (asked === undefined) return;
    const result = await removeCredential(() =>
      unwrap(
        api.DELETE("/api/application/users/{user_id}/ssh-keys/{ssh_key_id}", {
          params: { path: { user_id: target.id, ssh_key_id: asked.id } },
        }),
      ),
    );
    removal.removed(asked.id);
    await queryClient.cancelQueries({ queryKey: options.queryKey, exact: true });
    queryClient.setQueryData(options.queryKey, (data) =>
      data === undefined ? data : { ...data, data: data.data.filter((key) => key.id !== asked.id) },
    );
    setNotice(
      result === "gone"
        ? t`The SSH key “${askedName}” was already gone.`
        : t`The SSH key “${askedName}” was removed. ${target.username} was signed out everywhere.`,
    );
  }

  return (
    <>
      <RefreshKeys label={t`Refresh the SSH keys`} query={query} />
      <KeysFrame
        query={query}
        loadingLabel={t`Loading SSH keys…`}
        errorTitle={t`The SSH keys could not be loaded`}
      >
        {({ data: list }) =>
          list.length === 0 ? (
            <EmptyNote>{t`${target.username} has no SSH key.`}</EmptyNote>
          ) : (
            <ul
              aria-label={t`SSH keys of ${target.username}`}
              className="flex min-w-0 flex-col divide-y"
            >
              {list.map((key) => (
                <SectionRow
                  key={key.id}
                  actions={
                    mayDelete && (
                      <Button
                        variant="destructive"
                        size="sm"
                        aria-label={t`Remove SSH key ${key.name}`}
                        {...removal.control(key.id)}
                        onClick={() => {
                          setAsked(key);
                          setOpen(true);
                        }}
                      >
                        <Trans>Remove</Trans>
                      </Button>
                    )
                  }
                >
                  <span className="min-w-0 font-medium break-words">{key.name}</span>
                  <Mono className="text-muted-foreground">{`${key.type} ${key.fingerprint}`}</Mono>
                  <span className="text-sm text-muted-foreground">
                    <Trans>
                      Created <ListTime at={key.created_at} />
                    </Trans>
                  </span>
                </SectionRow>
              ))}
            </ul>
          )
        }
      </KeysFrame>
      <div ref={noticeRef} tabIndex={-1} className="outline-none">
        <ActionStatus>{notice}</ActionStatus>
      </div>
      <SudoConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t`Remove the SSH key “${askedName}” of ${target.username}?`}
        description={
          <>
            {asked !== undefined && (
              // Two keys may carry the same name; the fingerprint tells them apart.
              <p translate="no" className="font-mono break-all text-foreground">
                {asked.fingerprint}
              </p>
            )}
            <p>
              <Trans>The key can no longer be used to sign in to SFTP.</Trans>
            </p>
            <SignedOut name={target.username} />
            <p>
              <Plural
                value={others}
                _0="It is the last SSH key of this user."
                one="# other SSH key stays."
                other="# other SSH keys stay."
              />
            </p>
          </>
        }
        confirmLabel={t`Remove key`}
        pendingLabel={t`Removing…`}
        finalFocus={removal.finalFocus}
        onConfirm={remove}
      />
    </>
  );
}
