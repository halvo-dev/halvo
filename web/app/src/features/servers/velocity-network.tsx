// Velocity network preset (audit J-08): the default Velocity egg takes its
// forwarding secret from VELOCITY_FORWARDING_SECRET, the default Paper egg
// accepts forwarded players with VELOCITY_ENABLED, ONLINE_MODE off and the same
// secret in VELOCITY_SECRET. The create form fills these from a server on the
// same node, so nobody copies forwarding.secret by hand. Secrets are read from
// the admin server resource straight into the form, never into the shared
// query cache (S-13).
import { Trans, useLingui } from "@lingui/react/macro";
import { useId, useRef, useState } from "react";
import { Label } from "@/components/ui/label";
import { selectClass } from "@/features/eggs/form-fields";
import { type AdminServerListItem, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

/** Velocity reads its forwarding secret from this environment variable. */
export const FORWARDING_SECRET_ENV = "VELOCITY_FORWARDING_SECRET";
/** The Paper egg's copy of the proxy's forwarding secret. */
export const BACKEND_SECRET_ENV = "VELOCITY_SECRET";
/** The Paper egg's "behind a Velocity proxy" switch. */
export const BACKEND_ENABLED_ENV = "VELOCITY_ENABLED";
/** The Paper egg's server.properties online-mode. */
export const ONLINE_MODE_ENV = "ONLINE_MODE";

/** The variables that hold a forwarding secret and get a "Generate" button. */
export const SECRET_ENVS: readonly string[] = [FORWARDING_SECRET_ENV, BACKEND_SECRET_ENV];

const ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

/**
 * A new forwarding secret: 32 characters of the eggs' alphabet
 * (`^[A-Za-z0-9_-]+$`), 192 bits from the browser's CSPRNG. The alphabet has
 * 64 characters, so the low six bits of each byte are uniform.
 */
export function generateSecret(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return Array.from(bytes, (byte) => ALPHABET[byte & 63]).join("");
}

/**
 * The value of one variable of a server, read from the admin resource
 * (admin.servers.read, which includes hidden values). `undefined` when the
 * server's egg does not declare the variable.
 */
export async function readServerVariable(
  serverId: string,
  envName: string,
): Promise<string | undefined> {
  const data = await unwrap(
    api.GET("/api/application/servers/{server_id}", {
      params: { path: { server_id: serverId } },
    }),
  );
  return data.variables.find((variable) => variable.env_name === envName)?.value;
}

/**
 * Picks the Velocity proxy a Paper backend sits behind: copies the proxy's
 * forwarding secret into VELOCITY_SECRET and turns the backend switches to
 * "behind Velocity". Every server of the node is listed; one without a
 * forwarding secret gives an error and changes nothing.
 */
export function ProxyPicker({
  formId,
  servers,
  onPick,
}: {
  formId: string;
  /** Servers on the selected node; undefined before a node is chosen. */
  servers: AdminServerListItem[] | undefined;
  onPick: (secret: string, proxyName: string) => void;
}) {
  const { t, i18n } = useLingui();
  const pickerId = `${formId}-proxy`;
  const statusId = useId();
  const options = servers ?? [];
  const [pending, setPending] = useState(false);
  const [pickError, setPickError] = useState<string | undefined>(undefined);
  const [picked, setPicked] = useState<string | undefined>(undefined);
  // Answers of an older pick are dropped.
  const generation = useRef(0);
  const hint =
    servers === undefined
      ? t`Select a node first to pick a Velocity proxy on it.`
      : options.length === 0
        ? t`There are no other servers on this node yet. Create the Velocity proxy first, or generate a secret here and copy it to the proxy later.`
        : t`Copies the proxy's forwarding secret, turns "Behind a Velocity proxy" on and online mode off.`;

  async function pick(serverId: string, name: string) {
    generation.current += 1;
    const mine = generation.current;
    setPickError(undefined);
    setPicked(undefined);
    setPending(true);
    try {
      const secret = await readServerVariable(serverId, FORWARDING_SECRET_ENV);
      if (mine !== generation.current) return;
      if (secret === undefined) {
        setPickError(
          t`This server is not a Velocity proxy of the default egg; it has no forwarding secret variable.`,
        );
      } else if (secret === "") {
        setPickError(
          t`This proxy has no forwarding secret in Halvo yet. Set it in the proxy's startup settings first, or generate one here and copy it to the proxy.`,
        );
      } else {
        onPick(secret, name);
        setPicked(name);
      }
    } catch (error) {
      if (mine !== generation.current) return;
      setPickError(failureText(i18n, error, t`The proxy could not be loaded. Try again.`));
    } finally {
      if (mine === generation.current) setPending(false);
    }
  }

  return (
    <div className="flex min-w-0 flex-col gap-1">
      <Label htmlFor={pickerId} className="text-sm font-normal">
        <Trans>Use the secret of a Velocity proxy on this node</Trans>
      </Label>
      <select
        id={pickerId}
        className={selectClass}
        disabled={options.length === 0}
        defaultValue=""
        aria-busy={pending}
        aria-describedby={`${pickerId}-hint ${statusId}`}
        onChange={(event) => {
          const select = event.currentTarget;
          const name = select.selectedOptions[0]?.textContent ?? "";
          if (select.value !== "") void pick(select.value, name);
        }}
      >
        <option value="">{t`Choose a Velocity proxy`}</option>
        {options.map((candidate) => (
          <option key={candidate.id} value={candidate.id}>
            {candidate.name}
          </option>
        ))}
      </select>
      <p id={`${pickerId}-hint`} className="text-sm break-words text-muted-foreground">
        {hint}
      </p>
      <p id={statusId} role="status" className="text-sm break-words text-muted-foreground">
        {pending
          ? t`Reading the proxy's forwarding secret…`
          : picked !== undefined
            ? t`Secret copied from ${picked}. Behind a Velocity proxy is on and online mode is off.`
            : ""}
      </p>
      {pickError !== undefined && (
        <p role="alert" className="text-sm break-words text-destructive">
          {pickError}
        </p>
      )}
    </div>
  );
}
