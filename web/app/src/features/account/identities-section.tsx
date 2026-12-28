// Linked external accounts (SPEC-0009 D13, D14, D43, D63; AC-15): list,
// link (sudo, then a top-level navigation to the provider; the callback
// returns to this page) and unlink (sudo; refused when it is the last way to
// sign in, 409 identity_last_login_method).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LinkIcon } from "lucide-react";
import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import {
  accountQueryKey,
  identitiesQueryOptions,
  oauthProvidersQueryOptions,
} from "@/features/account/account-queries";
import {
  changeFailureText,
  EmptyNote,
  ListTime,
  QueryFrame,
  SectionCard,
  SectionRow,
  SudoConfirmDialog,
} from "@/features/account/account-ui";
import { useSudo } from "@/features/auth/sudo";
import { useRemovalFocus } from "@/lib/action-focus";
import {
  api,
  type Identity,
  type IdentityProviderKind,
  type OAuthProvider,
  unwrap,
} from "@/lib/api";

/** The start of linking: a top-level GET the panel answers with 302 (D63). */
export function identityLinkHref(provider: Pick<OAuthProvider, "id">): string {
  return `/api/client/account/identities/${encodeURIComponent(provider.id)}/link`;
}

export function useProviderKindLabel() {
  const { t } = useLingui();
  return (kind: IdentityProviderKind): string => {
    switch (kind) {
      case "oidc":
        return t`OpenID Connect`;
      case "discord":
        return "Discord";
      case "github":
        return "GitHub";
      case "steam":
        return "Steam";
      case "facebook":
        return "Facebook";
      case "x":
        return "X";
      case "bitbucket":
        return "Bitbucket";
    }
  };
}

/** Leaves the SPA for the provider; replaced in tests. */
export const navigation = { assign: (href: string) => window.location.assign(href) };

export function IdentitiesSection() {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const kindLabel = useProviderKindLabel();
  const identities = useQuery(identitiesQueryOptions);
  const providers = useQuery(oauthProvidersQueryOptions);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const removal = useRemovalFocus(headingRef);
  const [unlinking, setUnlinking] = useState<Identity | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [notice, setNotice] = useState<string | undefined>(undefined);

  async function link(provider: OAuthProvider) {
    setFailure(undefined);
    try {
      if (await sudo.ensure()) navigation.assign(identityLinkHref(provider));
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  async function askUnlink(identity: Identity) {
    setFailure(undefined);
    setNotice(undefined);
    try {
      if (await sudo.ensure()) setUnlinking(identity);
    } catch (error) {
      setFailure(changeFailureText(i18n, error));
    }
  }

  const linked = new Set((identities.data?.data ?? []).map((identity) => identity.idp_id));
  const linkable = (providers.data?.data ?? []).filter((provider) => !linked.has(provider.id));

  return (
    <SectionCard
      title={t`Linked accounts`}
      headingRef={headingRef}
      description={<Trans>Sign in with an account of another service.</Trans>}
    >
      {failure !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {failure}
        </p>
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {notice ?? ""}
      </p>
      <QueryFrame
        query={identities}
        loadingLabel={t`Loading your linked accounts…`}
        errorTitle={t`Your linked accounts could not be loaded`}
      >
        {(list) =>
          list.data.length === 0 ? (
            <EmptyNote>
              <Trans>No external account is linked.</Trans>
            </EmptyNote>
          ) : (
            <ul aria-label={t`Linked accounts`} className="flex min-w-0 flex-col divide-y">
              {list.data.map((identity) => (
                <SectionRow
                  key={identity.id}
                  actions={
                    <Button
                      {...removal.control(identity.id)}
                      variant="outline"
                      aria-label={t`Unlink ${identity.idp_name}`}
                      onClick={() => void askUnlink(identity)}
                    >
                      <Trans>Unlink</Trans>
                    </Button>
                  }
                >
                  <p className="font-medium break-words">{identity.idp_name}</p>
                  <p className="text-sm break-words text-muted-foreground tabular-nums">
                    {identity.external_name ?? kindLabel(identity.kind)}
                    {" · "}
                    <Trans>
                      Linked <ListTime at={identity.created_at} />
                    </Trans>
                  </p>
                </SectionRow>
              ))}
            </ul>
          )
        }
      </QueryFrame>
      {linkable.length > 0 && (
        <div className="flex min-w-0 flex-col gap-2">
          <p className="text-sm font-medium">
            <Trans>Link another account</Trans>
          </p>
          <ul className="flex flex-wrap gap-2">
            {linkable.map((provider) => (
              <li key={provider.id} className="max-w-full">
                <Button
                  size="wrap"
                  variant="outline"
                  className="max-w-full text-start"
                  onClick={() => void link(provider)}
                >
                  <LinkIcon aria-hidden="true" />
                  <span className="min-w-0 break-words">{t`Link ${provider.name}`}</span>
                </Button>
              </li>
            ))}
          </ul>
        </div>
      )}
      <SudoConfirmDialog
        open={unlinking !== undefined}
        onOpenChange={(open) => {
          if (!open) setUnlinking(undefined);
        }}
        title={t`Unlink ${unlinking?.idp_name ?? ""}?`}
        description={<Trans>You can no longer sign in with this account.</Trans>}
        confirmLabel={t`Unlink`}
        pendingLabel={t`Unlinking…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          if (unlinking === undefined) return;
          await unwrap(
            api.DELETE("/api/client/account/identities/{identity_id}", {
              params: { path: { identity_id: unlinking.id } },
            }),
          );
          removal.removed(unlinking.id);
          setNotice(t`${unlinking.idp_name} was unlinked.`);
          await queryClient.invalidateQueries({ queryKey: accountQueryKey });
        }}
      />
    </SectionCard>
  );
}
