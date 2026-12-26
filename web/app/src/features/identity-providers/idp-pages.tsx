import { NoAccess } from "@/features/admin/admin-ui";
// Admin identity providers (SPEC-0009 D13, D14, D43, D49, D89; AC-15):
// `/admin/identity-providers` (list, delete), `/new` and `/$idpId` (edit,
// redirect address). Reading needs `admin.settings.read`, changes
// `admin.settings.manage` (hidden only; the panel decides, S-01).

import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { LogInIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Button, buttonVariants } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import { EmptyState } from "@/components/ui/empty-state";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { StateLabel } from "@/components/ui/state-mark";
import { QueryFrame, SectionCard, SudoConfirmDialog } from "@/features/account/account-ui";
import {
  AdminQueryFrame,
  BackLink,
  framedItemClass,
  framedListClass,
  ListSkeleton,
  rowLinkClass,
} from "@/features/admin/admin-ui";
import { useSudo } from "@/features/auth/sudo";
import { IdentityProviderForm, useKindLabel } from "@/features/identity-providers/idp-form";
import { pageHeading, useRemovalFocus } from "@/lib/action-focus";
import { api, type IdentityProvider, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

const providersQueryKey = ["identity-providers"] as const;

export function IdentityProvidersPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const kindLabel = useKindLabel();
  const canRead = canPerform(user, "admin.settings.read");
  const canManage = canPerform(user, "admin.settings.manage");
  // D89: every new provider is a new login authority, so the panel takes it
  // from a root admin only.
  const canCreate = canManage && user?.root_admin === true;
  const providers = useQuery({
    queryKey: providersQueryKey,
    queryFn: () => unwrap(api.GET("/api/application/identity-providers")),
    enabled: canRead,
  });
  const [removing, setRemoving] = useState<IdentityProvider | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const removal = useRemovalFocus(pageHeading);

  return (
    <>
      <PageHeader
        title={t`Sign-in providers`}
        description={
          <Trans>Let users sign in with OpenID Connect, Discord, GitHub or Steam.</Trans>
        }
        action={
          canRead &&
          canCreate && (
            <Link to="/admin/identity-providers/new" className={buttonVariants({})}>
              <PlusIcon aria-hidden="true" />
              <Trans>New provider</Trans>
            </Link>
          )
        }
      />
      {!canRead ? (
        <NoAccess>
          <Trans>You do not have permission to see the sign-in providers.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-4">
          <p role="status" className="text-sm break-words empty:sr-only">
            {notice ?? ""}
          </p>
          <div className="flex min-w-0 flex-col gap-3">
            <AdminQueryFrame
              query={providers}
              skeleton={<ListSkeleton rows={2} />}
              loadingLabel={t`Loading sign-in providers…`}
              errorTitle={t`The sign-in providers could not be loaded`}
            >
              {(list) =>
                list.data.length === 0 ? (
                  <EmptyState
                    icon={<LogInIcon />}
                    title={<Trans>No sign-in provider yet</Trans>}
                    description={
                      <Trans>
                        No provider is set up. Users sign in with their password or a passkey.
                      </Trans>
                    }
                  />
                ) : (
                  <ul aria-label={t`Sign-in providers`} className={framedListClass}>
                    {list.data.map((provider) => (
                      <li
                        key={provider.id}
                        className={cn(
                          framedItemClass,
                          "flex-row items-start justify-between gap-3",
                        )}
                      >
                        <div className="flex min-w-0 flex-col gap-1">
                          <p className="flex min-w-0 flex-wrap items-center gap-2 font-medium">
                            <Link
                              to="/admin/identity-providers/$idpId"
                              params={{ idpId: provider.id }}
                              className={rowLinkClass}
                            >
                              {provider.name}
                            </Link>
                            {provider.enabled ? (
                              <StateLabel state="running">{t`On`}</StateLabel>
                            ) : (
                              <StateLabel state="offline">{t`Off`}</StateLabel>
                            )}
                          </p>
                          <p className="text-sm break-words text-muted-foreground">
                            {kindLabel(provider.kind)}
                            {" · "}
                            {provider.identity_count === 1
                              ? t`1 linked account`
                              : t`${provider.identity_count} linked accounts`}
                            {provider.create_users && ` · ${t`creates accounts`}`}
                            {provider.link_by_email && ` · ${t`links by email`}`}
                          </p>
                        </div>
                        {canManage && (
                          <Button
                            {...removal.control(provider.id)}
                            variant="ghost"
                            size="icon"
                            className="-my-1 text-muted-foreground"
                            aria-label={t`Delete provider ${provider.name}`}
                            onClick={() => {
                              setNotice(undefined);
                              setRemoving(provider);
                            }}
                          >
                            <Trash2Icon aria-hidden="true" />
                          </Button>
                        )}
                      </li>
                    ))}
                  </ul>
                )
              }
            </AdminQueryFrame>
          </div>
        </div>
      )}
      <SudoConfirmDialog
        open={removing !== undefined}
        onOpenChange={(open) => {
          if (!open) setRemoving(undefined);
        }}
        title={t`Delete the provider “${removing?.name ?? ""}”?`}
        description={
          <Trans>
            The links to this provider are removed; the user accounts stay and sign in another way.
            A provider that is the only way to sign in for some user cannot be deleted.
          </Trans>
        }
        confirmLabel={t`Delete provider`}
        pendingLabel={t`Deleting…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          if (removing === undefined) return;
          await unwrap(
            api.DELETE("/api/application/identity-providers/{idp_id}", {
              params: { path: { idp_id: removing.id } },
            }),
          );
          removal.removed(removing.id);
          setNotice(t`The provider “${removing.name}” was deleted.`);
          await queryClient.invalidateQueries({ queryKey: providersQueryKey });
        }}
      />
    </>
  );
}

export function NewIdentityProviderPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const sudo = useSudo();
  const queryClient = useQueryClient();
  return (
    <>
      <BackLink to="/admin/identity-providers">
        <Trans>All sign-in providers</Trans>
      </BackLink>
      <PageHeader title={t`New sign-in provider`} />
      {!canPerform(user, "admin.settings.manage") ? (
        <NoAccess>
          <Trans>You do not have permission to see the sign-in providers.</Trans>
        </NoAccess>
      ) : user?.root_admin !== true ? (
        <NoAccess>
          <Trans>
            Only root admins can add a sign-in provider, after confirming their identity.
          </Trans>
        </NoAccess>
      ) : (
        <div className="min-w-0">
          <IdentityProviderForm
            readOnly={false}
            onCancel={() => void navigate({ to: "/admin/identity-providers" })}
            onCreate={async (body) => {
              const created = await sudo.run(() =>
                unwrap(api.POST("/api/application/identity-providers", { body })),
              );
              await queryClient.invalidateQueries({ queryKey: providersQueryKey });
              await navigate({
                to: "/admin/identity-providers/$idpId",
                params: { idpId: created.id },
                ignoreBlocker: true,
              });
            }}
          />
        </div>
      )}
    </>
  );
}

export function EditIdentityProviderPage({ idpId }: { idpId: string }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const navigate = useNavigate();
  const sudo = useSudo();
  const queryClient = useQueryClient();
  const canRead = canPerform(user, "admin.settings.read");
  const provider = useQuery({
    queryKey: [...providersQueryKey, idpId],
    queryFn: () =>
      unwrap(
        api.GET("/api/application/identity-providers/{idp_id}", {
          params: { path: { idp_id: idpId } },
        }),
      ),
    enabled: canRead,
  });
  return (
    <>
      <BackLink to="/admin/identity-providers">
        <Trans>All sign-in providers</Trans>
      </BackLink>
      <PageHeader title={provider.data?.name ?? t`Sign-in provider`} />
      {!canRead ? (
        <NoAccess>
          <Trans>You do not have permission to see the sign-in providers.</Trans>
        </NoAccess>
      ) : (
        <div className="flex min-w-0 flex-col gap-5">
          <QueryFrame
            query={provider}
            loadingLabel={t`Loading the provider…`}
            errorTitle={t`The provider could not be loaded`}
          >
            {(data) => (
              <>
                <RedirectAddress uri={data.redirect_uri} />
                <IdentityProviderForm
                  key={data.id}
                  provider={data}
                  readOnly={!canPerform(user, "admin.settings.manage")}
                  onCancel={() => void navigate({ to: "/admin/identity-providers" })}
                  onUpdate={async (body) => {
                    const updated = await sudo.run(() =>
                      unwrap(
                        api.PATCH("/api/application/identity-providers/{idp_id}", {
                          params: { path: { idp_id: idpId } },
                          body,
                        }),
                      ),
                    );
                    queryClient.setQueryData([...providersQueryKey, idpId], updated);
                    await queryClient.invalidateQueries({
                      queryKey: providersQueryKey,
                      exact: true,
                    });
                    return updated;
                  }}
                />
              </>
            )}
          </QueryFrame>
        </div>
      )}
    </>
  );
}

/** The fixed callback address to register at the provider (D13). */
function RedirectAddress({ uri }: { uri: string }) {
  const { t } = useLingui();
  const inputRef = useRef<HTMLInputElement>(null);
  return (
    <SectionCard
      title={t`Redirect address`}
      description={
        <Trans>Register this address at the provider as the redirect or callback URL.</Trans>
      }
    >
      <div className="flex min-w-0 flex-col gap-2 sm:flex-row">
        <Label htmlFor="idp-redirect-uri" className="sr-only">
          {t`Redirect address`}
        </Label>
        <Input
          ref={inputRef}
          id="idp-redirect-uri"
          readOnly
          value={uri}
          translate="no"
          className="h-10 min-w-0 font-mono"
          onFocus={(event) => event.currentTarget.select()}
        />
        <CopyButton value={uri} className="shrink-0" onFailed={() => inputRef.current?.select()} />
      </div>
    </SectionCard>
  );
}
