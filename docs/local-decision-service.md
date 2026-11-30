# Local Decision Service

The Decision Service is an optional shared semantic service. The Go application, primary LLM, and existing policy/tool/task components remain authoritative for execution, permissions, and state. When no compatible model is active, decisions return an uncertain/unavailable result and the existing AKES path continues.

## Runtime and model lifecycle

The first adapter is Julia 1.5 ONNX INT8. It uses the `shota3506/onnxruntime-purego` Go binding and the Go `hostfog/tokenizer` package. The AKES binary remains `CGO_ENABLED=0`; ONNX Runtime is an optional, separately managed native library loaded through PureGo. The built-in catalog pins both model artifacts and their SHA-256 hashes. Model repository scripts are never executed.

On Linux amd64 and arm64, Local Model Manager obtains the pinned ONNX Runtime 1.23.2 shared library from its official PyPI wheel, verifies the wheel hash and size, and extracts only shared libraries into the AKES model data directory. This does not install Python. The wheel targets glibc 2.27 or newer. Runtime and model files live under `storage.data_dir/models`, outside SQLite and Git. Import accepts an ONNX file and tokenizer JSON; adapter compatibility is tested before a model can be activated. Installation is staged, verified, and atomically renamed. Active model versions and runtimes in use cannot be removed.

Use **Settings → Local Decision Models** to download the catalog model, inspect compatibility, activate/deactivate it, import a compatible ONNX model, check for catalog updates, and remove unused model/runtime files. Advanced settings control inference CPU threads and timeout. Runtime settings can only be changed while the service is inactive. The service is disabled by default unless enabled in configuration or through model activation. Cloud fallback is not provided.

## Decision contract and safety

`internal/decision` contains typed `classify`, `choose`, `evaluate`, and `verify` operations, capability checks, versioned profiles, and a Julia adapter. Results record profile/model versions, scores, confidence, duration, status, and uncertainty. Requests are bounded to Julia's 1024-token input; inputs exceeding the adapter's safe budget are truncated and marked uncertain. The runtime batches requests through one loaded session.

Conversation intent, tool, memory, file, response, critic, and terminal-risk integrations are advisory. The existing Tool Registry determines what is available; policy, approvals, sandboxing, and deterministic checks continue to decide what may execute. Terminal risk recommendations currently run in shadow mode. No classifier output authorizes an action or closes a task.

Memory classification only filters low-value proposals and suggests duplicate relations using existing FTS results. It does not activate, update, or delete a memory. Task acceptance requires separate, current-revision artifact evidence for each criterion. A user with access to the task records the criterion outcome after AKES hashes the referenced workspace artifact. Missing evidence and failed deterministic checks block completion.

## Diagnostics and validation

Model installation, download progress, compatibility status, active model, managed runtime, decision profile, recommendation, confidence, uncertainty, fallback, and duration are available through the Local Models settings and structured logs. Sensitive action arguments and document contents are not included in decision diagnostics.

NYX Linux x86_64 audit results, integration remediation, and limitations are recorded in [the Julia audit handoff](julia-decision-audit-handoff.md) and [the comprehensive quality audit](julia-decision-quality-audit.md). The managed lifecycle and real inference passed on a temporary data directory. On the current 100-case / 23-profile corpus, INT8 accuracy was 47% and original FP32 accuracy was 46%; probability argmax agreed on 99% of cases. State pollution from tool schemas has been eliminated, memory retrieval made fail-open, and benchmark cases partitioned into 50-case tuning and 50-case held-out evaluation sets (50% tuning / 44% eval). Do not treat Julia output as a policy decision, task completion proof, or verified fact. Keep safety-sensitive profiles advisory/shadow-only. ADR-018, ADR-019, and ADR-020 in [docs/decisions.md](decisions.md) define the formal invariants.

## Extending providers

Add a provider that implements the `decision.Provider` interface and declares its supported capabilities. Add or version a profile in `internal/decision/profiles.go`. Keep model format/runtime compatibility in an adapter, not in business logic. Add evaluation examples and tests before using any profile in a safety-sensitive or completion decision. The model manager's current compatibility validator intentionally supports the Julia ONNX/tokenizer adapter; other model families require their own validator and adapter.
