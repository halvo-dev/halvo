// Package shared holds the few building blocks that both the panel and the
// daemon need: tokens, safehttp, ids, errors and version.
//
// Only code that is genuinely shared belongs here. internal/shared must never
// import internal/panel or internal/daemon (checked by tools/repocheck).
package shared
