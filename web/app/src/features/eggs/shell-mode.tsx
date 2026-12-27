// Shell mode (SPEC-0002 D63 to D67) in plain words: what it changes, for the import
// preview, where confirming switches it on, and for an egg that already runs in it.
import { Trans, useLingui } from "@lingui/react/macro";
import { SquareTerminalIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import { RadioField } from "@/features/eggs/form-fields";
import type { EggDefinition } from "@/lib/api";

export type StartupMode = NonNullable<EggDefinition["startup_mode"]>;

/** Absent means the argument list, the default (D63). */
export function isShellMode(definition: Pick<EggDefinition, "startup_mode">): boolean {
  return definition.startup_mode === "shell";
}

export function useStartupModeLabel(): (mode: StartupMode | undefined) => string {
  const { t } = useLingui();
  return (mode) => (mode === "shell" ? t`Shell mode` : t`Argument list, without a shell`);
}

/** `draft`: the admin chose shell mode in the editor and has not saved it. */
export function ShellModeCallout({ context }: { context: "preview" | "egg" | "draft" }) {
  return (
    <Callout
      data-shell-mode={context}
      icon={<SquareTerminalIcon aria-hidden="true" />}
      title={
        context === "draft" ? (
          <Trans>Shell mode starts when you save</Trans>
        ) : (
          <Trans>This egg runs in shell mode</Trans>
        )
      }
      description={
        context === "preview" ? (
          <Trans>
            Its startup command needs a shell. Shell mode is switched on when you confirm the
            import, not before.
          </Trans>
        ) : context === "draft" ? (
          <Trans>
            Every startup command is now one line below. Check it before you save: the start script
            of Java images splits arguments at blanks, even inside quotes, and leaves out empty
            ones.
          </Trans>
        ) : (
          <Trans>The start script of the image runs the startup command as one line.</Trans>
        )
      }
      detailsLabel={<Trans>What shell mode changes</Trans>}
      details={
        <ul className="flex max-w-prose list-disc flex-col gap-1.5 ps-4">
          <li>
            <Trans>
              Normally Halvo starts the program itself with a fixed list of arguments, and no shell
              reads the command. In shell mode the start script of the image runs the whole line in
              the container, as Pterodactyl and Pelican do.
            </Trans>
          </li>
          <li>
            <Trans>
              Values that server owners enter never become part of the line; the script reads them
              from the environment. The container keeps the same isolation and the same limits.
            </Trans>
          </li>
          <li>
            <Trans>
              An image whose script evaluates such a value can run it as a command. Whoever may
              change that variable can then run commands in their own container.
            </Trans>
          </li>
          <li>
            <Trans>
              Some images print the line on the console, with the values of hidden variables in it.
            </Trans>
          </li>
          <li>
            <Trans>A node with an older daemon cannot start servers of this egg.</Trans>
          </li>
        </ul>
      }
    />
  );
}

/** The choice in the egg editor; the editor writes every command for the chosen mode. */
export function StartupModeChoice({
  mode,
  keepsArguments,
  onChange,
}: {
  mode: StartupMode | undefined;
  /** The argument list would give back arguments from before the change to shell mode. */
  keepsArguments: boolean;
  onChange: (mode: StartupMode | undefined) => void;
}) {
  const { t } = useLingui();
  return (
    <RadioField<StartupMode>
      pointer="/startup_mode"
      legend={t`How the startup command runs`}
      value={mode ?? "argv"}
      // The argument list is the default and is written as an absent field.
      onChange={(next) => onChange(next === "shell" ? "shell" : undefined)}
      options={[
        {
          value: "shell",
          label: t`Shell mode`,
          hint: t`The start script of the image runs the command as one line.`,
        },
        {
          value: "argv",
          label: t`Argument list, without a shell`,
          hint:
            mode === "shell" && keepsArguments
              ? t`Halvo starts the program itself. The arguments of this egg come back as they were. Changes to the startup line do not go into them.`
              : t`Halvo starts the program itself. It never splits a startup line for you and refuses shell syntax.`,
        },
      ]}
    />
  );
}
