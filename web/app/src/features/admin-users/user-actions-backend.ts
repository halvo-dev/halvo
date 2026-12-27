// TASK-0594: preferences, keys, the reset mail and the suspension of all servers
// of another user. Their routes are in the contract, but the panel still answers
// 501 not_implemented, so a real panel does not offer them. The page asks only
// here; the mock build implements them.

/** Set `ready` to `true` once the panel serves these routes. */
export const userActionsBackend = { ready: import.meta.env.MODE === "mock" };
