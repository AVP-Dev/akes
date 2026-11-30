# Domain Glossary

> A single vocabulary of project terms. Prevents naming ambiguity across code, database, and documentation.

| Term | Code / Technology | Definition and Usage Context |
|---|---|---|
| **User** | `User` | A registered account with a defined set of roles. |
| **Tenant / Project** | `Tenant / Project` | An isolated workspace or site within a multi-tenant system. |
| **Queued Job** | `Job / Task` | A unit of asynchronous work in a BullMQ / Redis queue. |
| **Contract** | `Contract / DTO` | A strictly typed data structure for an exchange interface (Zod, Pydantic, TypeScript interface). |
| **Invariant** | `Invariant` | A system condition or constraint that must not be violated under any circumstances. |
| **Vector Index** | `pgvector / HNSW` | A PostgreSQL extension and graph index structure (Hierarchical Navigable Small World) for high-speed semantic embedding search in RAG. |
| **Verification Gate** | `Verification Gate` | Project-defined checks and evidence used to verify changes, selected according to impact and applicable invariants. |
| **Acceptance Gate** | `Acceptance Gate` | Full, unfiltered execution of the active profile with at least one required check and all required checks passing; acceptance also needs evidence for applicable invariants. |
| **Confirmation Gate** | `Confirmation Gate` | Explicit human approval before changing an agreed contract, performing an irreversible operation, or exceeding an authorized boundary. |
| **PaaS Deployment** | `Coolify / Dokploy` | Self-hosted container and deployment management platforms based on Docker / Linux. |
| **Documentation Agent** | `Context7 MCP` | A protocol and tool for retrieving current official library documentation to avoid hallucinations of outdated APIs. |
