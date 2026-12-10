# Documentation

- [Domain vocabulary](../CONTEXT.md)
- [Architecture](technical/architecture.md), [integration contracts](technical/integration-contracts.md), [cursor-paginated listings](technical/pagination.md), [execution analytics](technical/analytics.md), [webhook chaos](technical/chaos.md)
- [Echopoint skill](../skills/echopoint/SKILL.md): the public guide a customer's coding agent reads from its raw URL.
  Keep it self-contained (absolute links only) and update it with every command or flag it cites.
- [Authentication](auth.md), [flows](flows.md), [monitors](monitors.md), [environment management](environment-management.md), [specs](specs.md), [status pages](status-pages.md), [MCP (served by the API)](mcp.md), [raw API calls](api.md), [GitHub Action](github-action.md)
- [Product administration scope](technical/administration-scope.md)
- [Setup](development/setup.md), [testing](development/testing.md), [command conventions](development/command-conventions.md), [troubleshooting](development/troubleshooting.md), [agent workflow](development/agent-workflow.md)
- [Publication and consumer installation](runbooks/deployment.md), [rollback](runbooks/rollback.md)
- [Architecture decisions](adr/README.md)
- Postmortems: [2026-10-22 blank workspace header (SEV2)](postmortems/2026-10-22-blank-workspace-header.md), [2026-11-09 anonymous release download (SEV4)](postmortems/2026-11-09-anonymous-release-download.md), [2026-11-20 CLI lacked contract_nodes (SEV3)](postmortems/2026-11-20-cli-lacked-contract-nodes.md)

Existing capability docs keep their published paths and remain authoritative. New implemented capability docs belong under `technical/`; add research or postmortems only for actual proposals or incidents.
