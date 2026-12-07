# ADR-0019: The daemon opens the control channel to the panel outbound

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (decision card E-01 on the architecture draft)

## Context

In Wings, the panel calls the daemon's HTTP API, and the daemon calls a second API on the panel. Both sides have to be able to reach each other, there are two auth paths, and lost callbacks lead to bugs (transfer stays `transferring`, backup notification gets lost; parity list E3). Details: `docs/architecture/02-panel-daemon-contract.md` §1.

## Decision

The Halvo Daemon opens a persistent, outbound connection to the panel (HTTP/2, bidirectional stream for commands and events plus normal RPCs). The panel does not call the daemon itself for the control path. The data path (console, upload/download, backup download, SFTP) still runs directly from the browser to the node.

## Rejected alternatives

- **Both sides call each other via HTTP (like Wings):** well known, but two directions, two auth paths, separate recovery paths.
- **Everything via the panel, including console and files:** nodes without a public port, but the panel becomes the bottleneck.

## Consequences

- The panel does not need to be able to reach any node; online/offline is known immediately.
- After every connection setup, a reconciliation runs (desired/actual state with generations, running operations), so that the panel always gets a final result.
- The panel needs connection management (registry, heartbeats, backpressure). Multiple panel instances will later have to route commands to the right instance (E-07).
- For the data path, nodes still need a public HTTPS and SFTP port with valid TLS.
- The same pattern can be reused for a later cloud connection (guardrail "outbound connections only", 04).
- Protocol per the draft: ConnectRPC with Protobuf (recommendation, no ADR yet).
