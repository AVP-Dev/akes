# Julia 1.5 / Decision Service audit handoff

Status: investigation in progress. This note records observed behavior and verified evidence for the next reviewer. It is not an acceptance or release sign-off.

## Confirmed NYX evidence

- Host observed over SSH: Linux x86_64, kernel `7.0.0-43-generic`; Intel Xeon E5-2650 v4, 12 cores / 24 threads; 48,109,248 KiB RAM. Production AKES was left running and untouched. All model tests used a disposable `/tmp` workspace and temporary SQLite database.
- Ran the opt-in `TestManagedJuliaLifecycleNYX` through `Local Model Manager`: pinned download, SHA-256 verification, compatibility validation, activation, real inference, persisted active-row reload after closing/reopening SQLite, adapter reload/inference, deactivation, model/runtime removal, reinstall, inference, and second removal. The lifecycle test passed in 75.66 s. This simulates manager/database restart and adapter reload; it does **not** restart the running AKES binary or prove `Application.New` restart behavior.
- Managed ONNX Runtime 1.23.2 loaded the catalog ONNX model and tokenizer on NYX; ONNX Opset 23 session creation and inference succeeded. Main AKES remains `CGO_ENABLED=0`; ORT was extracted from the pinned official PyPI wheel into the temporary AKES model directory. No Python process was part of AKES inference.
- Downloaded model bytes: 160,827,846; installed model plus tokenizer: 195,191,034 bytes. Verified model SHA-256 `fd04616db5ffe62ab60046177866693e425aa55b5dcc99b8cdfcbd768df1e24a`; tokenizer SHA-256 `609d8f4c067cd3950f88594c5a802616cea245823836ef5848ee4fc40aab5b6f`.
- Four-thread INT8 measurements: install 23.7 s; adapter cold start 2.02 s; warm single-request p50 63.3 ms, p95/p99 134.0 ms; eight concurrent callers completed in 573 ms. Sampled process RSS was about 820 MiB after warm runs and about 959 MiB after the 100-case corpus; these are sampled RSS values, not a measured peak. A 4-thread, eight-profile conversation preflight is exercised by the current lifecycle test, but the added 1/2/4/8 thread sweep has not yet been rerun.
- The versioned `akes_decisions_v1` set now contains 100 cases across all 23 registered profiles, with Russian, English, Belarusian, German, mixed/contextual and safety cases. INT8 accuracy was 47/100; 62/100 results were marked uncertain; 9 incorrect choices had confidence >= 0.90. `action_risk` accuracy was 2/8, with four false `allow` choices. `verification_completeness` made a high-confidence wrong `verified` choice for a failed required check (0.992 confidence). The set is a first diagnostic corpus, not a statistically sufficient certification set.
- FP32 reference: the official SupersonicLabs runtime source at model revision `2b15c0ad9829a21d3bef81e349e17baa0c4471e8` was reviewed before use; it uses local safetensors/tokenizer files and PyTorch operations. It was run in a temporary Python 3.14.4 environment with CPU PyTorch `2.15.0+cpu`, tokenizer `0.23.3`, and safetensors `0.8.0`. FP32 checkpoint SHA-256 was verified as `f7e9e3ac7b2cddb83e553fede33bab43144d3e253df3f93d56f708b6ad8d0a26`; tokenizer hash matched the catalog.
- On the same 100 encoded requests, FP32 accuracy was 46/100. FP32 and INT8 argmax agreed on 99/100 cases; mean absolute candidate-probability difference was 0.00930 and maximum was 0.11743. The single argmax disagreement was in `memory_type`. The poor task accuracy is therefore present in FP32 too; it is not primarily caused by INT8 quantization.
- FP32 per-profile accuracy (case counts are small): `request_intent` 3/4; `request_complexity` 1/3; `context_relevance` 2/2; `memory_required` 1/2; `memory_candidate` 5/6; `memory_type` 1/4; `memory_durability` 1/2; `memory_relation` 1/6; `web_search_required` 4/8; `tool_required` 1/2; `tool_routing` 2/6; `file_processing` 2/5; `model_routing` 4/7; `task_complexity` 1/3; `execution_strategy` 4/7; `action_risk` 2/8; `approval_recommendation` 1/4; `plan_completeness` 1/3; `step_completeness` 2/3; `evidence_relevance` 1/3; `verification_completeness` 1/3; `acceptance_readiness` 3/4; `response_verification` 2/5.

## What the code actually does

- Every enabled conversation turn batches eight recommendations and appends confident results as optional system-prompt hints. `memory_required=true` can enable FTS retrieval; a confident `false` can suppress it. Project context is loaded from the explicit project binding, independently of Julia.
- Tool and web recommendations do not invoke or select tools. The existing capability pipeline filters available tools; the primary LLM retains native tool calling and server-side authorization. If web is unavailable, the current prompt says not to assume unavailable tools and to state a limitation when it blocks the request. The no-web-search end-to-end behavior has not been exercised on live answers.
- File classification is advisory text attached to already extracted content; it does not select or run OCR/Vision pipelines. Model routing and execution strategy are prompt hints, not dispatch decisions.
- `action_risk` is shadow-only logging. Policy Engine, command inspection, approvals, and sandbox remain authoritative. Do not enable automatic approvals from these results.
- `plan_completeness` can downgrade `ready`; Julia cannot promote an incomplete plan. The deterministic planning check currently searches requirement IDs in task title/description rather than inspecting a persisted plan artifact. Critic coverage and response-verification results are logged only. Verification/acceptance code gates remain deterministic and do not accept a Julia `verified` or `accepted` answer as proof.
- `memory_candidate` is a first-pass filter; saved entries remain candidates. `memory_relation` does not reliably identify the matched FTS result: current code returns the first hit regardless of the model's selected relation, and semantic updates/reinforcement/contradictions are not applied. Exact content hashing still provides deterministic duplicate protection.
- The service serializes model inference and provider replacement. The semaphore has one execution slot but no explicit bounded waiting queue or priority policy. Add bounded admission/timeouts only if needed by measured load; current concurrent test shows serialized queue delay.

## Code changes made during this audit

- Runtime overrides now persist and reload Decision enablement, model identity/version, runtime/model/tokenizer paths, ORT API version, and CPU threads. Activation supplies the catalog model ID/version to the adapter so decision diagnostics identify the installed version.
- `VerificationGate` now rejects persisted checks whose execution revision differs from the task's current revision.
- Added tests for those regressions, an opt-in managed NYX lifecycle/benchmark test, the 100-case versioned scenario corpus, and an optional `scripts/compare-julia-runtimes.py` FP32/INT8 comparison utility.
- Focused local `internal/config`, `internal/tasks`, `internal/modelmanager` tests passed. `internal/app` tests passed only after running outside the sandbox because an existing test opens a localhost listener. The full Agent Starter Kit Acceptance Gate has **not** been rerun after these changes.

## Review / next actions

1. Treat Julia 1.5 quality as **not ready for active semantic routing**. Keep action risk, approval, memory relation, plan/step/verification/acceptance, and response quality advisory or shadow-only until a larger independently labeled corpus and profile-specific acceptance thresholds pass.
2. The next reviewer should verify why current prompt construction serializes all confident hints and decide whether `memory_required=false` may safely suppress retrieval. Current evidence is too small to trust that negative decision.
3. Fix or explicitly defer the mismatch between `memory_relation` output and the FTS entry it is supposed to describe; add tests proving that duplicate/update/contradiction behavior is scoped to the correct user/project.
4. Planning Gate needs an actual plan artifact/interface; current task description check is not a completeness check. Preserve deterministic verification and acceptance gates.
5. Run the new 1/2/4/8 CPU-thread sweep, measure true peak RSS/CPU and chat preflight latency, and test a real AKES process restart in an isolated data directory. Compare live main-LLM A/B responses only with an isolated provider configuration; no such A/B was run in this audit.
6. Add a supported, independently reviewed multilingual/risk corpus and report confusion matrix, per-class precision/recall/F1, calibration, and high-confidence error rates. Do not treat 100 hand-labeled cases as release certification.
7. Revisit the `taskVisibleTo` admin exception in `internal/app/task_gate_handlers.go`: it currently grants any admin access to another user's gate/evidence endpoints. Updated `AGENTS.md` treats permission-model changes as Zone 2 and requires explicit Confirmation Gate alignment/ADR; do not silently change the ACL.
8. Run `./scripts/verify-project.sh` only after review fixes are complete. ARM64 model inference and Orange Pi remain untested and must remain unclaimed.

## Reproducible NYX commands

The lifecycle test is opt-in and uses `t.TempDir()` plus a temporary SQLite database. On an isolated Linux x86_64 host with network access:

```sh
AKES_RUN_JULIA_LIFECYCLE=1 \
AKES_TEST_JULIA_RESULTS_PATH=/tmp/akes-int8-scores.json \
go test ./internal/modelmanager -run TestManagedJuliaLifecycleNYX -count=1 -v
```

The FP32 comparison utility consumes that JSON plus the reviewed official runtime source and checksum-verified FP32 checkpoint. Python/PyTorch are benchmark-only and are not an AKES runtime dependency.
