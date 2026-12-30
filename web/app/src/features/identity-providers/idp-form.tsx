// The identity provider form (SPEC-0009 D13, D43, D44, D49, D78, D89; AC-15).
// Fields follow the kind: OIDC has issuer, discovery URL, scopes, algorithms,
// `azp`, private networks and a CA; Steam nothing; the others a client. Every
// kind says what leaves the panel before it is switched on (SPEC-0010 D56).
// The client secret is write-only: empty keeps the stored one. Changes that
// widen trust need a root admin in sudo mode (the panel decides; the sudo
// dialog opens on `sudo_required`, `root_session_required` is explained).
import { Trans, useLingui } from "@lingui/react/macro";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { SaveRow } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { changeFailureText, SectionCard } from "@/features/account/account-ui";
import { DataNotice } from "@/features/admin-settings/setting-notices";
import { checkboxClass, selectClass, textareaClass } from "@/features/eggs/form-fields";
import { useSaveRowInView } from "@/lib/action-focus";
import {
  ApiError,
  type IdentityProvider,
  type IdentityProviderAlg,
  type IdentityProviderCreate,
  type IdentityProviderKind,
  type IdentityProviderUpdate,
  isApiError,
} from "@/lib/api";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

/** The kinds of the panel, all of which the form offers. */
export const IDP_KINDS: readonly IdentityProviderKind[] = [
  "oidc",
  "discord",
  "github",
  "steam",
  "facebook",
  "x",
  "bitbucket",
];

/** The kinds that never tell the panel a confirmed email address (SPEC-0009 D14, D104). */
const WITHOUT_EMAIL: ReadonlySet<IdentityProviderKind> = new Set(["steam", "facebook", "x"]);

/**
 * Where a sign-in goes: the page the browser opens, the address that gets the
 * client secret and the code, and the one the panel then asks for the user
 * (internal/panel/auth/idp_adapters.go; SPEC-0009 D100).
 */
const HOSTS: Readonly<
  Record<Exclude<IdentityProviderKind, "oidc">, { browser: string; exchange: string; user: string }>
> = {
  discord: { browser: "discord.com", exchange: "discord.com", user: "discord.com" },
  github: { browser: "github.com", exchange: "github.com", user: "api.github.com" },
  steam: {
    browser: "steamcommunity.com",
    exchange: "steamcommunity.com",
    user: "steamcommunity.com",
  },
  facebook: {
    browser: "www.facebook.com",
    exchange: "graph.facebook.com",
    user: "graph.facebook.com",
  },
  x: { browser: "x.com", exchange: "api.x.com", user: "api.x.com" },
  bitbucket: { browser: "bitbucket.org", exchange: "bitbucket.org", user: "api.bitbucket.org" },
};
export const IDP_ALGS: readonly IdentityProviderAlg[] = ["RS256", "ES256", "EdDSA", "PS256"];
const DEFAULT_ALGS: readonly IdentityProviderAlg[] = ["RS256", "ES256", "EdDSA"];
const DEFAULT_SCOPES = "openid email profile";
const SCOPE_PATTERN = /^[!#-[\]-~]+$/;

type Field =
  | "name"
  | "client_id"
  | "client_secret"
  | "issuer"
  | "discovery_url"
  | "scopes"
  | "allowed_algs"
  | "ca_pem";

const FIELDS: readonly Field[] = [
  "name",
  "client_id",
  "client_secret",
  "issuer",
  "discovery_url",
  "scopes",
  "allowed_algs",
  "ca_pem",
];

interface Draft {
  kind: IdentityProviderKind;
  name: string;
  client_id: string;
  client_secret: string;
  issuer: string;
  discovery_url: string;
  scopes: string;
  allowed_algs: IdentityProviderAlg[];
  azp_required: boolean;
  allow_private_network: boolean;
  create_users: boolean;
  link_by_email: boolean;
  enabled: boolean;
  ca_pem: string;
}

function draftOf(provider: IdentityProvider | undefined): Draft {
  return {
    kind: provider?.kind ?? "oidc",
    name: provider?.name ?? "",
    client_id: provider?.client_id ?? "",
    client_secret: "",
    issuer: provider?.issuer ?? "",
    discovery_url: provider?.discovery_url ?? "",
    scopes: provider?.scopes.join(" ") ?? DEFAULT_SCOPES,
    allowed_algs: [...(provider?.allowed_algs ?? DEFAULT_ALGS)],
    azp_required: provider?.azp_required ?? true,
    allow_private_network: provider?.allow_private_network ?? false,
    create_users: provider?.create_users ?? false,
    link_by_email: provider?.link_by_email ?? false,
    // A new provider starts switched off: its redirect address exists only after creation.
    enabled: provider?.enabled ?? false,
    ca_pem: provider?.ca_pem ?? "",
  };
}

export function useKindLabel() {
  const { t } = useLingui();
  return (kind: IdentityProviderKind): string => {
    switch (kind) {
      case "oidc":
        return t`OpenID Connect (Google, GitLab, Keycloak, Microsoft, …)`;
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

/** The create body: only the fields of the kind. */
function createBody(draft: Draft): IdentityProviderCreate {
  const withEmail = !WITHOUT_EMAIL.has(draft.kind);
  const flags = {
    // Ticked before another kind was chosen, the box is gone and must not count.
    create_users: withEmail && draft.create_users,
    enabled: draft.enabled,
    ...(withEmail ? { link_by_email: draft.link_by_email } : {}),
  };
  if (draft.kind === "steam") return { kind: draft.kind, name: draft.name, ...flags };
  const client = {
    client_id: draft.client_id,
    ...(draft.client_secret !== "" ? { client_secret: draft.client_secret } : {}),
  };
  if (draft.kind !== "oidc") return { kind: draft.kind, name: draft.name, ...client, ...flags };
  return {
    kind: draft.kind,
    name: draft.name,
    ...client,
    ...flags,
    issuer: draft.issuer,
    ...(draft.discovery_url !== "" ? { discovery_url: draft.discovery_url } : {}),
    scopes: splitScopes(draft.scopes),
    allowed_algs: draft.allowed_algs,
    azp_required: draft.azp_required,
    allow_private_network: draft.allow_private_network,
    ca_pem: draft.ca_pem === "" ? null : draft.ca_pem,
  };
}

/** The update body: only what changed (the panel judges trust widening per field). */
function updateBody(draft: Draft, provider: IdentityProvider): IdentityProviderUpdate {
  const body: IdentityProviderUpdate = {};
  const before = draftOf(provider);
  if (draft.name !== before.name) body.name = draft.name;
  if (draft.enabled !== before.enabled) body.enabled = draft.enabled;
  if (draft.create_users !== before.create_users) body.create_users = draft.create_users;
  if (!WITHOUT_EMAIL.has(draft.kind) && draft.link_by_email !== before.link_by_email) {
    body.link_by_email = draft.link_by_email;
  }
  if (draft.kind === "steam") return body;
  if (draft.client_id !== before.client_id) body.client_id = draft.client_id;
  if (draft.client_secret !== "") body.client_secret = draft.client_secret;
  if (draft.kind !== "oidc") return body;
  if (provider.identity_count === 0) {
    if (draft.issuer !== before.issuer) body.issuer = draft.issuer;
    if (draft.discovery_url !== before.discovery_url && draft.discovery_url !== "") {
      body.discovery_url = draft.discovery_url;
    }
  }
  if (draft.scopes.trim() !== before.scopes.trim()) body.scopes = splitScopes(draft.scopes);
  if (draft.allowed_algs.toSorted().join() !== before.allowed_algs.toSorted().join()) {
    body.allowed_algs = draft.allowed_algs;
  }
  if (draft.azp_required !== before.azp_required) body.azp_required = draft.azp_required;
  if (draft.allow_private_network !== before.allow_private_network) {
    body.allow_private_network = draft.allow_private_network;
  }
  if (draft.ca_pem !== before.ca_pem) body.ca_pem = draft.ca_pem === "" ? null : draft.ca_pem;
  return body;
}

function splitScopes(value: string): string[] {
  return value.split(/\s+/).filter((scope) => scope !== "");
}

/** What a sign-in through a provider sends, and to whom; right at the switch. */
function ProviderDataNotice({ kind, id }: { kind: IdentityProviderKind; id: string }) {
  if (kind === "oidc") {
    return (
      <DataNotice name="idp" id={id}>
        <Trans>
          Nothing until a user clicks the button. Then the user's browser opens the provider's page,
          and the panel asks the provider who signed in, with the client ID, the client secret and
          the one-time code of this sign-in.
        </Trans>
      </DataNotice>
    );
  }
  const { browser, exchange, user } = HOSTS[kind];
  return (
    <DataNotice name="idp" id={id}>
      {kind === "steam" ? (
        <Trans>
          Nothing until a user clicks the button. Then the user's browser opens {browser}, and the
          panel has {exchange} confirm the answer.
        </Trans>
      ) : exchange !== user ? (
        <Trans>
          Nothing until a user clicks the button. Then the user's browser opens {browser}. The panel
          sends {exchange} the client ID, the client secret and the one-time code of this sign-in,
          and asks {user} who signed in.
        </Trans>
      ) : (
        <Trans>
          Nothing until a user clicks the button. Then the user's browser opens {browser}, and the
          panel asks {user} who signed in, with the client ID, the client secret and the one-time
          code of this sign-in.
        </Trans>
      )}
    </DataNotice>
  );
}

/** Where the client ID and the secret of a kind come from. */
function ClientSource({ kind }: { kind: IdentityProviderKind }) {
  switch (kind) {
    case "facebook":
      return <Trans>The app ID from your app at Meta for Developers.</Trans>;
    case "x":
      return <Trans>The OAuth 2.0 client ID from the X developer portal, not the API key.</Trans>;
    case "bitbucket":
      return (
        <Trans>The key of an OAuth consumer in the settings of your Bitbucket workspace.</Trans>
      );
    default:
      return <Trans>From the application you registered at the provider.</Trans>;
  }
}

export function IdentityProviderForm({
  provider,
  readOnly,
  onCreate,
  onUpdate,
  onCancel,
}: {
  provider?: IdentityProvider;
  readOnly: boolean;
  onCreate?: (body: IdentityProviderCreate) => Promise<void>;
  /** Resolves to the provider as the panel stored it. */
  onUpdate?: (body: IdentityProviderUpdate) => Promise<IdentityProvider>;
  onCancel: () => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const kindLabel = useKindLabel();
  // The stored provider the draft is compared with. A newer one from the panel
  // replaces it only while nothing is edited, so a reload never drops input.
  const [stored, setStored] = useState(provider);
  const [draft, setDraft] = useState<Draft>(() => draftOf(provider));
  const dirty = JSON.stringify(draft) !== JSON.stringify(draftOf(stored));
  if (provider?.updated_at !== stored?.updated_at && !dirty) {
    setStored(provider);
    setDraft(draftOf(provider));
  }
  const [errors, setErrors] = useState<Partial<Record<Field, string>>>({});
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const [status, setStatus] = useState("");
  useSaveRowInView(dirty);
  useUnsavedChangesGuard(dirty && !pending);
  const editing = provider !== undefined;
  const issuerLocked = editing && provider.identity_count > 0;
  // Facebook gives every app its own IDs of the same people (SPEC-0009 D100).
  const clientLocked = issuerLocked && provider.kind === "facebook";

  const set = <K extends keyof Draft>(key: K, value: Draft[K]) => {
    setStatus("");
    setDraft((current) => ({ ...current, [key]: value }));
  };

  function validate(): Partial<Record<Field, string>> {
    const found: Partial<Record<Field, string>> = {};
    const name = draft.name.trim();
    if (name === "" || [...name].length > 64) found.name = t`Enter a name of 1 to 64 characters.`;
    if (draft.kind !== "steam") {
      if (draft.client_id.trim() === "")
        found.client_id = t`Enter the client ID from the provider.`;
      if (!editing && draft.client_secret === "") {
        found.client_secret = t`Enter the client secret from the provider.`;
      }
    }
    if (draft.kind === "oidc") {
      if (!issuerLocked && !draft.issuer.startsWith("https://")) {
        found.issuer = t`Enter the issuer as an https:// address.`;
      }
      if (draft.discovery_url !== "" && !draft.discovery_url.startsWith("https://")) {
        found.discovery_url = t`Enter an https:// address or leave it empty.`;
      }
      const scopes = splitScopes(draft.scopes);
      if (scopes.length > 16 || scopes.some((scope) => !SCOPE_PATTERN.test(scope))) {
        found.scopes = t`Enter up to 16 scopes separated by spaces.`;
      }
      if (draft.allowed_algs.length === 0) found.allowed_algs = t`Choose at least one algorithm.`;
    }
    return found;
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending || readOnly) return;
    const found = validate();
    setErrors(found);
    setFailure(undefined);
    setStatus("");
    const first = FIELDS.find((field) => found[field] !== undefined);
    if (first !== undefined) {
      document.getElementById(`${id}-${first}`)?.focus();
      return;
    }
    const trimmed = { ...draft, name: draft.name.trim(), client_id: draft.client_id.trim() };
    const changes = stored === undefined ? undefined : updateBody(trimmed, stored);
    if (changes !== undefined && Object.keys(changes).length === 0) {
      setDraft(draftOf(stored));
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    try {
      if (changes === undefined) await onCreate?.(createBody(trimmed));
      else {
        const updated = await onUpdate?.(changes);
        setStored(updated);
        setDraft(draftOf(updated));
        setStatus(t`The provider was saved.`);
      }
    } catch (error) {
      const fieldErrors: Partial<Record<Field, string>> = {};
      if (error instanceof ApiError && error.code === "validation_failed") {
        for (const fieldError of error.fieldErrors) {
          const field = FIELDS.find((name) => fieldError.pointer.startsWith(`/${name}`));
          if (field !== undefined) fieldErrors[field] = t`The panel did not accept this value.`;
        }
      }
      if (Object.keys(fieldErrors).length > 0) {
        setErrors(fieldErrors);
        const field = FIELDS.find((name) => fieldErrors[name] !== undefined);
        if (field !== undefined) document.getElementById(`${id}-${field}`)?.focus();
      } else {
        setFailure(
          isApiError(error, "conflict")
            ? t`The provider was not saved: there are already 64 sign-in providers, the most a panel can have.`
            : changeFailureText(i18n, error),
        );
      }
    } finally {
      setPending(false);
    }
  }

  const describedBy = (field: Field, hint: boolean) =>
    [hint ? `${id}-${field}-hint` : "", errors[field] !== undefined ? `${id}-${field}-error` : ""]
      .filter(Boolean)
      .join(" ") || undefined;

  function textField(
    field: Exclude<Field, "allowed_algs" | "ca_pem">,
    label: string,
    value: string,
    hint?: ReactNode,
    extra: { type?: string; disabled?: boolean; autoComplete?: string } = {},
  ) {
    return (
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={`${id}-${field}`}>{label}</Label>
        <Input
          id={`${id}-${field}`}
          name={field}
          type={extra.type ?? "text"}
          value={value}
          readOnly={readOnly}
          disabled={extra.disabled}
          autoComplete={extra.autoComplete ?? "off"}
          spellCheck={false}
          className="h-10"
          onChange={(event) => set(field, event.currentTarget.value)}
          aria-invalid={errors[field] !== undefined}
          aria-describedby={describedBy(field, hint !== undefined)}
        />
        {hint !== undefined && (
          <p
            id={`${id}-${field}-hint`}
            className="text-sm break-words hyphens-manual text-muted-foreground"
          >
            {hint}
          </p>
        )}
        {errors[field] !== undefined && (
          <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
            {errors[field]}
          </p>
        )}
      </div>
    );
  }

  function flag(
    key: "create_users" | "link_by_email" | "enabled" | "azp_required" | "allow_private_network",
    label: string,
    hint: ReactNode,
    noticeId?: string,
  ) {
    const hintId = `${id}-${key}-hint`;
    return (
      <div className="flex min-w-0 flex-col gap-1">
        <Label htmlFor={`${id}-${key}`} className="w-fit cursor-pointer leading-snug">
          <input
            id={`${id}-${key}`}
            type="checkbox"
            className={checkboxClass}
            checked={draft[key]}
            disabled={readOnly}
            onChange={(event) => set(key, event.currentTarget.checked)}
            aria-describedby={noticeId === undefined ? hintId : `${hintId} ${noticeId}`}
          />
          {label}
        </Label>
        <p id={hintId} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      </div>
    );
  }

  return (
    <form
      noValidate
      onSubmit={(event) => void handleSubmit(event)}
      className="flex min-w-0 flex-col gap-5"
    >
      <SectionCard title={t`Connection`}>
        {/* TASK-0304 (density rule 3): two columns of fields from 1280 px. */}
        <div className="grid min-w-0 gap-5 xl:grid-cols-2 xl:gap-x-8">
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${id}-kind`}>{t`Kind`}</Label>
            <select
              id={`${id}-kind`}
              className={selectClass}
              value={draft.kind}
              disabled={editing || readOnly}
              onChange={(event) => {
                const kind = IDP_KINDS.find((value) => value === event.currentTarget.value);
                if (kind !== undefined) set("kind", kind);
              }}
              aria-describedby={`${id}-kind-hint`}
            >
              {(editing ? [draft.kind] : IDP_KINDS).map((kind) => (
                <option key={kind} value={kind}>
                  {kindLabel(kind)}
                </option>
              ))}
            </select>
            <p id={`${id}-kind-hint`} className="text-sm break-words text-muted-foreground">
              {editing ? (
                <Trans>The kind cannot change. Create a new provider instead.</Trans>
              ) : (
                <>
                  <Trans>
                    OpenID Connect covers most providers. The services listed by name have a kind of
                    their own.
                  </Trans>{" "}
                  <Trans>Facebook, X and Steam tell the panel no confirmed email address.</Trans>
                </>
              )}
            </p>
          </div>
          {textField(
            "name",
            t`Name on the sign-in page`,
            draft.name,
            <Trans>Shown as “Sign in with …”.</Trans>,
          )}
          {draft.kind !== "steam" && (
            <>
              {textField(
                "client_id",
                t`Client ID`,
                draft.client_id,
                clientLocked ? (
                  <Trans>
                    Accounts are linked to this provider, and Facebook gives every app its own IDs
                    of its users. So the app cannot change; create a new provider instead.
                  </Trans>
                ) : (
                  <ClientSource kind={draft.kind} />
                ),
                { disabled: clientLocked },
              )}
              {textField(
                "client_secret",
                t`Client secret`,
                draft.client_secret,
                editing ? (
                  provider.has_client_secret ? (
                    <Trans>A secret is stored. Leave the field empty to keep it.</Trans>
                  ) : (
                    <Trans>No secret is stored yet.</Trans>
                  )
                ) : undefined,
                { type: "password", autoComplete: "new-password" },
              )}
            </>
          )}
          {draft.kind === "oidc" && (
            <>
              {textField(
                "issuer",
                t`Issuer`,
                draft.issuer,
                issuerLocked ? (
                  <Trans>
                    Accounts are linked to this provider, so the issuer and the discovery URL cannot
                    change. Create a new provider for another issuer.
                  </Trans>
                ) : (
                  <Trans>
                    For example https://accounts.google.com. It must match the tokens exactly.
                  </Trans>
                ),
                { disabled: issuerLocked },
              )}
              {textField(
                "discovery_url",
                t`Discovery URL (optional)`,
                draft.discovery_url,
                <Trans>Empty: the issuer followed by /.well-known/openid-configuration.</Trans>,
                { disabled: issuerLocked },
              )}
              {textField(
                "scopes",
                t`Scopes`,
                draft.scopes,
                <Trans>
                  Separated by spaces. openid is always needed; email allows linking by email.
                </Trans>,
              )}
              <fieldset
                id={`${id}-allowed_algs`}
                tabIndex={-1}
                className="flex min-w-0 flex-col gap-1 xl:col-span-2"
                aria-describedby={describedBy("allowed_algs", false)}
              >
                <legend className="mb-1 text-sm font-medium">{t`Allowed signature algorithms`}</legend>
                <div className="flex flex-wrap gap-x-4 gap-y-1">
                  {IDP_ALGS.map((alg) => (
                    <Label
                      key={alg}
                      htmlFor={`${id}-alg-${alg}`}
                      className="min-h-6 w-fit cursor-pointer leading-snug font-normal pointer-coarse:min-h-11"
                    >
                      <input
                        id={`${id}-alg-${alg}`}
                        type="checkbox"
                        className={checkboxClass}
                        checked={draft.allowed_algs.includes(alg)}
                        disabled={readOnly}
                        onChange={(event) =>
                          set(
                            "allowed_algs",
                            event.currentTarget.checked
                              ? [...draft.allowed_algs, alg]
                              : draft.allowed_algs.filter((value) => value !== alg),
                          )
                        }
                      />
                      <span translate="no">{alg}</span>
                    </Label>
                  ))}
                </div>
                {errors.allowed_algs !== undefined && (
                  <p id={`${id}-allowed_algs-error`} className="text-sm text-destructive">
                    {errors.allowed_algs}
                  </p>
                )}
              </fieldset>
              {flag(
                "azp_required",
                t`Require the authorized party (azp) to be this client`,
                <Trans>Recommended. Turn it off only if the provider does not send azp.</Trans>,
              )}
              {flag(
                "allow_private_network",
                t`Allow private and loopback addresses`,
                <Trans>
                  Needed when the provider runs in your own network. Metadata addresses are always
                  refused.
                </Trans>,
              )}
              <div className="flex min-w-0 flex-col gap-2">
                <Label htmlFor={`${id}-ca_pem`}>{t`CA certificate (optional)`}</Label>
                <textarea
                  id={`${id}-ca_pem`}
                  rows={3}
                  spellCheck={false}
                  translate="no"
                  readOnly={readOnly}
                  value={draft.ca_pem}
                  onChange={(event) => set("ca_pem", event.currentTarget.value)}
                  className={cn(textareaClass, "font-mono text-xs")}
                  aria-invalid={errors.ca_pem !== undefined}
                  aria-describedby={describedBy("ca_pem", true)}
                />
                <p id={`${id}-ca_pem-hint`} className="text-sm break-words text-muted-foreground">
                  <Trans>
                    PEM, for a provider with its own certificate authority. Empty: the system roots.
                  </Trans>
                </p>
                {errors.ca_pem !== undefined && (
                  <p id={`${id}-ca_pem-error`} className="text-sm text-destructive">
                    {errors.ca_pem}
                  </p>
                )}
              </div>
            </>
          )}
        </div>
      </SectionCard>
      <SectionCard
        title={t`Accounts`}
        description={
          <Trans>
            Changes that widen who can sign in need a root administrator who confirms their
            identity.
          </Trans>
        }
      >
        <div className="grid min-w-0 gap-5 xl:grid-cols-2 xl:gap-x-8">
          {WITHOUT_EMAIL.has(draft.kind) ? (
            <p className="text-sm break-words text-muted-foreground" data-idp-no-email="">
              <Trans>
                This provider tells the panel no confirmed email address. Users link it in their
                account settings first; it cannot create accounts or link them by email.
              </Trans>
            </p>
          ) : (
            <>
              {flag(
                "create_users",
                t`Create an account for new users`,
                <Trans>
                  Without it, only users who linked the provider in their account settings can sign
                  in.
                </Trans>,
              )}
              {flag(
                "link_by_email",
                t`Link by confirmed email address`,
                <Trans>
                  Links to an existing account when both sides confirmed the same address. Never for
                  administrators.
                </Trans>,
              )}
            </>
          )}
          <div className="flex min-w-0 flex-col gap-3">
            {flag(
              "enabled",
              t`Show on the sign-in page`,
              editing ? (
                <Trans>Off by default. While it is on, users can sign in with the provider.</Trans>
              ) : (
                <Trans>
                  Off by default. Leave it off until the redirect address, shown after saving, is
                  registered at the provider.
                </Trans>
              ),
              `${id}-data-notice`,
            )}
            <ProviderDataNotice kind={draft.kind} id={`${id}-data-notice`} />
          </div>
        </div>
      </SectionCard>
      {!readOnly && (
        <SaveRow
          dirty={dirty}
          status={
            <p role="status" className="text-sm empty:sr-only">
              {status}
            </p>
          }
        >
          {failure !== undefined && (
            <p role="alert" className="w-full text-sm break-words text-destructive">
              {failure}
            </p>
          )}
          <Button
            type="submit"
            // An existing provider: saving leads only while there is something to save.
            variant={editing && !dirty && !pending ? "outline" : "default"}
            aria-busy={pending}
            aria-disabled={pending}
          >
            {pending ? t`Saving…` : editing ? t`Save changes` : t`Create provider`}
          </Button>
          <Button type="button" variant="outline" onClick={onCancel}>
            {editing ? <Trans>Back to the list</Trans> : <Trans>Cancel</Trans>}
          </Button>
        </SaveRow>
      )}
    </form>
  );
}
