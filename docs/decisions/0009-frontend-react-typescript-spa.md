# ADR-0009: The frontend is a single-page app with React + TypeScript

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 2")

## Context

01 listed React/TypeScript as "obvious, not formally decided". Pelican renders server-side with Filament/Livewire, Pterodactyl has a React SPA plus an old Blade/jQuery admin. Console, file editor and live charts are highly interactive. For agents, what counts is how much training knowledge and how many examples exist.

## Decision

The Halvo Panel gets a frontend as an **SPA with React and TypeScript**, for both the end-user and the admin area (no second admin frontend as in Pterodactyl). The Go backend provides an API for it.

## Rejected alternatives

- **Go templates + htmx:** one stack, shorter build chain; console, editor and live charts become tedious.
- **Svelte/SvelteKit:** lean and fast, but less training knowledge among agents.

## Consequences

- The API that the SPA uses is the same clean API that is needed for automation anyway (parity: Client and Application API).
- Lessons from Pterodactyl (`analyses/pterodactyl/00-overview.md` §4 "Frontend"): a single pattern for state/fetching, i18n from the start (at least DE/EN), accessibility (focus, real buttons, focus trap in modals), permission checks also for downloads and bulk actions, redirect on 401.
- Open: router, state/fetch library, UI components, editor (Monaco like Pelican or CodeMirror 6), terminal (xterm.js like both reference projects).
