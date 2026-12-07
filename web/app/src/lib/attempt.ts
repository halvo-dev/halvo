/**
 * `try … catch … finally` as a call (TASK-0299). React Compiler cannot lower a
 * `finally` clause, a `try` without `catch`, or a conditional (`?:`, `&&`,
 * `?.`, `??`) inside a `try` block; it then skips the whole component and the
 * component loses its memoization (`pnpm compiler:check`). Event handlers in
 * components call this instead of writing the statement: this module is not a
 * component or hook, so the compiler leaves it alone.
 *
 * `run`'s result is returned. A failure goes to `onError` and its result is
 * returned instead; without `onError` the failure is rethrown, like a `try`
 * without `catch`. `onSettled` runs last either way, like `finally`.
 */
export async function attempt<T, F = never>(
  run: () => T | Promise<T>,
  handlers: {
    onError?: (error: unknown) => F | Promise<F>;
    onSettled?: () => void | Promise<void>;
  } = {},
): Promise<T | F> {
  try {
    return await run();
  } catch (error) {
    if (handlers.onError === undefined) throw error;
    return await handlers.onError(error);
  } finally {
    await handlers.onSettled?.();
  }
}
