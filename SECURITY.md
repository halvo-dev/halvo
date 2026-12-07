# Security policy

Halvo runs game servers for untrusted tenants on shared hosts, so we treat security reports with priority. The threat model is in [docs/architecture/threat-model.md](docs/architecture/threat-model.md).

## Reporting a vulnerability

**Please do not open a public issue.** Report vulnerabilities privately through GitHub's private vulnerability reporting ("Security" tab → "Report a vulnerability") on this repository.

Please include the affected component (panel, daemon, installer), version, steps to reproduce and the impact you expect.

## What to expect

- Acknowledgement within 3 working days.
- An initial assessment within 10 working days.
- A fix or mitigation plan for confirmed issues, and credit in the advisory if you want it.
- Coordinated disclosure: we publish an advisory once a fix is released, at the latest 90 days after the report unless agreed otherwise.

## Supported versions

Until the first stable release, only the latest commit on `main` is supported.
