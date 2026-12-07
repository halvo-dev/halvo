// SPEC-0012 D54 (S-14, ADR-0030): the node page's runtime advisory warning.
// The node matched its Docker, containerd, runc and kernel versions against
// the signed advisory list; the panel only shows the result. Warn only:
// servers keep running.
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, ExternalLinkIcon, ShieldAlertIcon } from "lucide-react";
import { Callout } from "@/components/ui/callout";
import type { Node, Schemas } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

type AdvisorySeverity = Schemas["AdvisorySeverity"];
type RuntimeComponent = Schemas["RuntimeComponent"];

const CVE_ID = /^CVE-\d{4}-\d{4,7}$/u;

/** The public record of a CVE ID; built by the panel, never taken from the node. */
export function cveUrl(id: string): string | undefined {
  return CVE_ID.test(id) ? `https://www.cve.org/CVERecord?id=${id}` : undefined;
}

function useLabels() {
  const { t } = useLingui();
  const severity: Record<AdvisorySeverity, string> = {
    low: t`low`,
    medium: t`medium`,
    high: t`high`,
    critical: t`critical`,
  };
  const component: Record<RuntimeComponent, string> = {
    docker: "Docker",
    containerd: "containerd",
    runc: "runc",
    kernel: t`Kernel`,
  };
  return { severity, component };
}

export function RuntimeAdvisoryAlert({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const labels = useLabels();
  const advisories = node.runtime_advisories ?? [];
  const list = node.advisory_list;
  const issued =
    node.advisories_issued_at !== null && node.advisories_issued_at !== undefined
      ? formatDateTime(node.advisories_issued_at, i18n.locale)
      : null;
  return (
    <>
      {advisories.length > 0 && (
        // TASK-0309 (density rule 10): the risk stays visible; the matched
        // advisories and the fix sit behind the disclosure. Static page
        // content, so no live region.
        <Callout
          variant="destructive"
          data-warning="runtime-advisories"
          icon={<ShieldAlertIcon aria-hidden="true" />}
          title={<Trans>Known vulnerability in the container runtime</Trans>}
          description={<Trans>Servers keep running, but a container escape may be possible.</Trans>}
          detailsLabel={<Trans>Advisories and fix</Trans>}
          details={
            <>
              <p>
                <Trans>
                  Update one of the listed components on the node to the fixed version or newer, or
                  install your distribution's patched package.
                </Trans>
              </p>
              <ul className="flex flex-col gap-1.5" aria-label={t`Matched advisories`}>
                {advisories.map((advisory) => {
                  const href = cveUrl(advisory.id);
                  const severity = labels.severity[advisory.severity];
                  return (
                    <li key={advisory.id} className="min-w-0 break-words">
                      {href !== undefined ? (
                        <a
                          href={href}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1 font-mono font-medium underline underline-offset-3"
                        >
                          {advisory.id}
                          <ExternalLinkIcon aria-hidden="true" className="size-3.5 shrink-0" />
                          <span className="sr-only">{t`(opens in a new tab)`}</span>
                        </a>
                      ) : (
                        <span className="font-mono font-medium">{advisory.id}</span>
                      )}{" "}
                      <span>{t`Severity: ${severity}`}</span>
                      <ul className="ms-4 list-disc">
                        {advisory.matches.map((match) => {
                          const component = labels.component[match.component];
                          const installed = match.installed;
                          const fixed = match.fixed;
                          return (
                            <li key={match.component} className="break-all">
                              <Trans>
                                {component} {installed} is installed; fixed in {fixed}.
                              </Trans>
                            </li>
                          );
                        })}
                      </ul>
                    </li>
                  );
                })}
              </ul>
            </>
          }
        />
      )}
      {(list === "outdated" || list === "missing" || list === "keys_missing") && (
        <Callout
          data-warning="advisory-list"
          icon={<CircleAlertIcon aria-hidden="true" />}
          title={
            list === "outdated" ? (
              <Trans>The vulnerability list is outdated</Trans>
            ) : (
              <Trans>The node cannot check for runtime vulnerabilities</Trans>
            )
          }
          // TASK-0309: already one or two short sentences (74 px before); a
          // disclosure would make it taller, so the Callout has no details.
          description={
            list === "outdated" ? (
              issued !== null ? (
                <Trans>
                  The node's list is from {issued}. Check that the node can reach its release
                  source; it fetches the list every 6 hours.
                </Trans>
              ) : (
                <Trans>
                  Check that the node can reach its release source; it fetches the list every 6
                  hours.
                </Trans>
              )
            ) : list === "missing" ? (
              <Trans>
                The node has no verified vulnerability list yet. Check that it can reach its release
                source.
              </Trans>
            ) : (
              <Trans>
                The daemon has no release keys, so it cannot verify the vulnerability list. Install
                an official Halvo release on the node.
              </Trans>
            )
          }
        />
      )}
    </>
  );
}
