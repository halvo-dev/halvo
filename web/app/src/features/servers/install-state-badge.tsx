import { useLingui } from "@lingui/react/macro";
import { Badge, type BadgeTone } from "@/components/ui/badge";
import type { InstallState } from "@/lib/api";

/** The install state of a server (SPEC-0002 § Behavior 5), separate from provisioning and runtime. */
export function useInstallStateLabel() {
  const { t } = useLingui();
  return (state: InstallState): string => {
    switch (state) {
      case "pending":
        return t`Install pending`;
      case "running":
        return t`Installing`;
      case "succeeded":
        return t`Installed`;
      case "failed":
        return t`Install failed`;
      case "skipped":
        return t`Install skipped`;
    }
  };
}

export function InstallStateBadge({ state }: { state: InstallState }) {
  const label = useInstallStateLabel();
  const tone: BadgeTone =
    state === "succeeded"
      ? "success"
      : state === "failed"
        ? "danger"
        : state === "skipped"
          ? "neutral"
          : // DESIGN.md "Status": installing is the dashed ring (info).
            "info";
  return (
    <Badge data-install-state={state} className="px-2.5 py-0.5" tone={tone} dot>
      {label(state)}
    </Badge>
  );
}
