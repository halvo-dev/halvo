import { useLingui } from "@lingui/react/macro";
import { CopyButton } from "@/components/ui/copy-button";
import type { NodeCheck } from "@/lib/api";

type FirewallManager = NonNullable<NodeCheck["firewall_manager"]>;

/**
 * The allow commands for halvod's blocked ports, one per line, exactly as
 * `halvod doctor` and node.sh print them (TASK-0223, TASK-0240): ufw one
 * rule per port; firewalld a permanent and the same runtime rule, never
 * `--reload`. The ports are validated 1–65535 by the panel.
 */
export function firewallCommands(manager: FirewallManager, ports: readonly number[]): string[] {
  if (manager === "ufw") {
    return ports.map((port) => `sudo ufw allow ${port}/tcp`);
  }
  const args = ports.map((port) => ` --add-port=${port}/tcp`).join("");
  return [`sudo firewall-cmd --permanent${args}`, `sudo firewall-cmd${args}`];
}

/** The firewall warning's commands with a copy button (TASK-0240). */
export function FirewallCommands({
  manager,
  ports,
}: {
  manager: FirewallManager;
  ports: readonly number[];
}) {
  const { t } = useLingui();
  const commands = firewallCommands(manager, ports).join("\n");
  return (
    <span className="flex min-w-0 flex-col items-start gap-2">
      <pre
        data-testid="firewall-commands"
        translate="no"
        className="max-w-full overflow-x-auto rounded-lg border bg-muted p-3 font-mono text-xs break-all whitespace-pre-wrap text-foreground"
      >
        <code>{commands}</code>
      </pre>
      <CopyButton value={commands} label={t`Copy the firewall commands`} />
    </span>
  );
}
