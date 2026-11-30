# Local Decision Service

The Decision Service is an optional shared semantic service. The Go application, primary LLM, and existing policy/tool/task components remain authoritative for execution, permissions, and state. When no compatible model is active, decisions return an uncertain/unavailable result and the existing AKES path continues.

## Runtime and model lifecycle

The primary recommended local decision model is **Julia 2 INT8** (`supersoniclabs/julia-2-int8`), with **Julia 2 INT4** (`supersoniclabs/julia-2-int4`) available as a lightweight alternative (1.16 GB). Julia 1.5 (`supersoniclabs/julia-1.5`) is retained for legacy compatibility.

Julia 2 executes via a managed child inference process communicating over `stdin`/`stdout` using line-delimited JSON (NDJSON). This architecture guarantees that the main AKES binary preserves `CGO_ENABLED=0` and requires no CGo or native library compilation. Python with `torch`, `safetensors`, `tokenizers`, and `numpy` is an optional, managed dependency. If not present on the host, Local Model Manager automatically provisions a private virtualenv at `models/runtimes/julia2-venv` and installs CPU-optimized packages via `pip`.

The Local Model Manager and Julia 2 adapter handle the complete process lifecycle:
- **On-demand execution:** The child process is started lazily upon the first decision request or explicit model activation.
- **Process reuse:** The process stays active across turn decisions to avoid repeated model loading latencies (~7.2s cold start vs ~220–470ms warm inference).
- **Batching & shared state optimization:** Requests evaluated against the same turn state are grouped in `julia2_runner.py` into a single state forward pass (`shared=True`), reducing turn hint evaluation latency by ~45% (~1.79s for 8 profiles vs 3.22s unbatched). Distinct requests across different states are batched by sequence length (~346ms/item).
- **Idle unloading:** After 10 minutes of inactivity, the adapter gracefully shuts down the child process, returning system memory back to 0 MB.
- **Crash recovery:** If the child process terminates unexpectedly or a pipe breaks, the adapter automatically detects the failure, restarts the process, and retries the in-flight request.
- **Pre-flight resource checks:** Before downloading or activating, AKES checks actual free RAM (>= 2.0 GB for INT8, >= 1.5 GB for INT4; parsed via `vm_stat` on Darwin and `/proc/meminfo` on Linux) and free disk space without arbitrary hardcoded limits.
- **Concurrency & cancellation safety:** Request calls are serialized and thread-safe. Context cancellations gracefully terminate in-flight child execution and reinitialize the stdio stream cleanly without desynchronization. Model switches while inference is active are rejected fail-closed until active leases are released.
- **Clean shutdown:** When AKES shuts down, all active runner processes receive clean termination commands followed by SIGKILL if unresponsive, preventing zombie processes.

Use **Settings → Local Decision Models** to download the catalog model, inspect compatibility, activate/deactivate it, switch between INT8 and INT4, import custom models, check for catalog updates, and remove unused model files. Advanced settings control CPU threads and request timeouts. The service is disabled by default unless explicitly enabled. Cloud fallback is not provided.

## Decision contract and safety

`internal/decision` contains typed `classify`, `choose`, `evaluate`, and `verify` operations, capability checks, versioned profiles, and a Julia adapter. Results record profile/model versions, scores, confidence, duration, status, and uncertainty. Requests are bounded to Julia's 1024-token input; inputs exceeding the adapter's safe budget are truncated and marked uncertain. The runtime batches requests through one loaded session.

Conversation intent, tool, memory, file, response, critic, and terminal-risk integrations are advisory. The existing Tool Registry determines what is available; policy, approvals, sandboxing, and deterministic checks continue to decide what may execute. Terminal risk recommendations currently run in shadow mode. No classifier output authorizes an action or closes a task.

Memory classification only filters low-value proposals and suggests duplicate relations using existing FTS results. It does not activate, update, or delete a memory. Task acceptance requires separate, current-revision artifact evidence for each criterion. A user with access to the task records the criterion outcome after AKES hashes the referenced workspace artifact. Missing evidence and failed deterministic checks block completion.

## Diagnostics and validation

Model installation, download progress, compatibility status, active model, managed runtime, decision profile, recommendation, confidence, uncertainty, fallback, and duration are available through the Local Models settings and structured logs. Sensitive action arguments and document contents are not included in decision diagnostics.

NYX Linux x86_64 audit results, integration remediation, and limitations are recorded in [the Julia audit handoff](julia-decision-audit-handoff.md) and [the comprehensive quality audit](julia-decision-quality-audit.md). The managed lifecycle and real inference passed on a temporary data directory. On the current 100-case / 23-profile corpus, INT8 accuracy was 47% and original FP32 accuracy was 46%; probability argmax agreed on 99% of cases. State pollution from tool schemas has been eliminated, memory retrieval made fail-open, and benchmark cases partitioned into 50-case tuning and 50-case held-out evaluation sets (50% tuning / 44% eval). Do not treat Julia output as a policy decision, task completion proof, or verified fact. Keep safety-sensitive profiles advisory/shadow-only. ADR-018, ADR-019, and ADR-020 in [docs/decisions.md](decisions.md) define the formal invariants.

## Extending providers

Add a provider that implements the `decision.Provider` interface and declares its supported capabilities. Add or version a profile in `internal/decision/profiles.go`. Keep model format/runtime compatibility in an adapter, not in business logic. Add evaluation examples and tests before using any profile in a safety-sensitive or completion decision. The model manager's current compatibility validator intentionally supports the Julia ONNX/tokenizer adapter; other model families require their own validator and adapter.
