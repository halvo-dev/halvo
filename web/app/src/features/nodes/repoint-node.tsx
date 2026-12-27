// SPEC-0012 D58: deliberately re-enroll against the current panel origin.
import { Trans, useLingui } from "@lingui/react/macro";
import { useRef, useState } from "react";
import { SettingsSection } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { EnrollmentPanel } from "@/features/nodes/enrollment-panel";
import { plainRowClass } from "@/features/nodes/node-settings-ui";
import { api, type Enrollment, type Node, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

export function RepointNode({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const button = useRef<HTMLButtonElement>(null);
  const [enrollment, setEnrollment] = useState<Enrollment>();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string>();

  async function prepare() {
    if (pending) return;
    setPending(true);
    setError(undefined);
    try {
      const fresh = await unwrap(
        api.POST("/api/application/nodes/{node_id}/enrollment-token", {
          params: { path: { node_id: node.id } },
        }),
      );
      setEnrollment({
        ...fresh,
        command: fresh.command.replace(/^halvod enroll\b/, "halvod enroll --force"),
      });
    } catch (error) {
      setError(failureText(i18n, error, t`No new enrollment token could be issued. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <SettingsSection id="node-panel-address" title={t`Change the panel address or certificate pin`}>
      <div className={cn(plainRowClass, "flex flex-col items-start gap-3")}>
        <p className="text-sm break-words text-muted-foreground">
          <Trans>
            Existing nodes keep their enrolled panel address. Keep the previous endpoint reachable
            until you run the new enrollment command on this node. The command uses the current
            panel URL and certificate pin.
          </Trans>
        </p>
        <Button
          size="wrap"
          ref={button}
          variant="outline"
          className="max-w-full text-start"
          aria-busy={pending}
          aria-disabled={pending}
          onClick={() => void prepare()}
        >
          {pending ? t`Preparing command…` : t`Prepare re-point and re-pin command`}
        </Button>
        <p className="text-sm break-words text-muted-foreground">
          <Trans>
            Run the command as root on the node, then restart halvod with{" "}
            <code translate="no" className="font-mono text-xs">
              sudo systemctl restart halvod
            </code>
            .
          </Trans>
        </p>
        {error !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
        {enrollment !== undefined && (
          <div className="w-full min-w-0">
            <EnrollmentPanel
              node={node}
              enrollment={enrollment}
              onClose={() => {
                setEnrollment(undefined);
                button.current?.focus();
              }}
            />
          </div>
        )}
      </div>
    </SettingsSection>
  );
}
