// The unsaved input of a node's forms (settings, tags, macvlan pool). Each form
// has its own save, and all of them stay mounted while the tab changes, also to
// the ports, which have their own path. So one guard watches all of them and
// asks once, when the person leaves the node.
import { createContext, type ReactNode, use, useCallback, useEffect, useId, useState } from "react";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

type Report = (form: string, dirty: boolean) => void;

const DraftContext = createContext<Report | undefined>(undefined);

export function NodeDrafts({ nodeId, children }: { nodeId: string; children: ReactNode }) {
  const [dirty, setDirty] = useState<readonly string[]>([]);
  const report = useCallback<Report>(
    (form, on) =>
      setDirty((current) => {
        if (current.includes(form) === on) return current;
        return on ? [...current, form] : current.filter((entry) => entry !== form);
      }),
    [],
  );
  useUnsavedChangesGuard(dirty.length > 0, { keepWithin: `/admin/nodes/${nodeId}` });
  return <DraftContext value={report}>{children}</DraftContext>;
}

/** Tells the node page whether this form holds input that is not saved. */
export function useNodeDraft(dirty: boolean): void {
  const form = useId();
  const report = use(DraftContext);
  useEffect(() => {
    report?.(form, dirty);
    return () => report?.(form, false);
  }, [report, form, dirty]);
}

/** For a form with uncontrolled inputs: one of them differs from its stored value. */
export function hasUnsavedInput(form: HTMLFormElement): boolean {
  return [...form.elements].some(
    (element) => element instanceof HTMLInputElement && element.value !== element.defaultValue,
  );
}
