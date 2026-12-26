import { type ReactNode, useId } from "react";

/** One part of the technical details: a heading and its facts, no card in a card. */
export function DetailGroup({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  return (
    <section aria-labelledby={id} className="flex min-w-0 flex-col gap-3">
      <h3 id={id} className="text-[15px] leading-5 font-semibold">
        {title}
      </h3>
      {children}
    </section>
  );
}
