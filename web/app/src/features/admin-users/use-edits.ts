import { useState } from "react";

/**
 * The entries of a form over the values the panel holds: only what the admin
 * changed is kept, so everything else follows a newer reading by itself, and a
 * save sends the change on top of the latest one. With `saving`, an entry typed
 * back to the stored value counts as well, because that value is about to change.
 */
export function useEdits<T extends object>(stored: T, saving: boolean) {
  const [edits, setEdits] = useState<Partial<T>>({});

  function change<K extends keyof T>(field: K, value: T[K]) {
    setEdits((current) =>
      !saving && value === stored[field]
        ? without(current, (key) => key === field)
        : { ...current, [field]: value },
    );
  }

  /** After a save: drops the entries that were `sent`, not what was typed since. */
  function settle(sent: Partial<T>) {
    setEdits((current) => without(current, (key) => current[key] === sent[key]));
  }

  return { values: { ...stored, ...edits }, edits, change, settle, reset: () => setEdits({}) };
}

function without<T extends object>(edits: Partial<T>, drop: (key: keyof T) => boolean): Partial<T> {
  return Object.fromEntries(
    Object.entries(edits).filter(([key]) => !drop(key as keyof T)),
  ) as Partial<T>;
}
