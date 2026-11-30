#!/usr/bin/env python3
"""Compare saved AKES ONNX INT8 decisions with the official Julia FP32 runtime.

This optional validation utility is not used by AKES at runtime. Run it only
against reviewed official runtime source, a checksum-verified checkpoint, and
the JSON output from the opt-in NYX lifecycle test.
"""

import argparse
import json
import math
import sys
from pathlib import Path


def probabilities(logits):
    top = max(logits)
    weights = [math.exp(value - top) for value in logits]
    total = sum(weights)
    return [value / total for value in weights]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--runtime-dir", required=True, type=Path, help="reviewed Julia runtime source directory")
    parser.add_argument("--checkpoint-dir", required=True, type=Path, help="checksum-verified FP32 Julia checkpoint")
    parser.add_argument("--int8-results", required=True, type=Path, help="AKES ONNX result JSON from NYX")
    parser.add_argument("--output", required=True, type=Path, help="write comparison JSON here")
    parser.add_argument("--threads", type=int, default=4)
    args = parser.parse_args()

    sys.path.insert(0, str(args.runtime_dir))
    from julia15 import Runtime

    cases = json.loads(args.int8_results.read_text(encoding="utf-8"))
    if not cases:
        raise SystemExit("INT8 result set is empty")
    rows = []
    for case in cases:
        request = case["request"]
        operation = request["Operation"]
        kind = "noul" if operation == "verify" else "score" if operation == "evaluate" else "choice"
        rows.append({
            "state": request["State"],
            "question": request["Question"],
            "type": kind,
            "options": [candidate["Description"] for candidate in case["candidates"]],
        })

    runtime = Runtime(
        args.checkpoint_dir,
        device="cpu",
        dtype="float32",
        threads=args.threads,
        cache_entries=0,
        warmup=True,
    )
    logits = runtime.logits(rows)
    if len(logits) != len(cases):
        raise SystemExit(f"FP32 returned {len(logits)} rows for {len(cases)} inputs")

    deltas = []
    argmax_matches = 0
    high_confidence_argmax_disagreements = 0
    per_profile = {}
    output_cases = []
    for case, raw_logits in zip(cases, logits):
        candidates = case["candidates"]
        fp32 = probabilities(raw_logits)
        ids = [candidate["ID"] for candidate in candidates]
        int8_scores = case["decision"]["scores"]
        int8 = [int8_scores[candidate_id] for candidate_id in ids]
        delta = [abs(a - b) for a, b in zip(int8, fp32)]
        deltas.extend(delta)
        fp32_choice = ids[max(range(len(fp32)), key=fp32.__getitem__)]
        int8_choice = case["decision"]["choice"]
        same = fp32_choice == int8_choice
        argmax_matches += int(same)
        if not same and max(max(fp32), case["decision"]["confidence"]) >= 0.90:
            high_confidence_argmax_disagreements += 1
        counts = per_profile.setdefault(case["profile"], {"cases": 0, "argmax_matches": 0, "max_abs_delta": 0.0, "abs_delta_sum": 0.0, "values": 0})
        counts["cases"] += 1
        counts["argmax_matches"] += int(same)
        counts["max_abs_delta"] = max(counts["max_abs_delta"], max(delta))
        counts["abs_delta_sum"] += sum(delta)
        counts["values"] += len(delta)
        output_cases.append({
            "id": case["id"],
            "profile": case["profile"],
            "expected": case["expected"],
            "int8_choice": int8_choice,
            "fp32_choice": fp32_choice,
            "int8_confidence": case["decision"]["confidence"],
            "fp32_confidence": max(fp32),
            "max_abs_probability_delta": max(delta),
            "int8_probabilities": dict(zip(ids, int8)),
            "fp32_probabilities": dict(zip(ids, fp32)),
        })

    for counts in per_profile.values():
        counts["mean_abs_probability_delta"] = counts.pop("abs_delta_sum") / counts.pop("values")
    report = {
        "checkpoint": str(args.checkpoint_dir),
        "fp32_runtime": runtime.info(),
        "cases": len(cases),
        "argmax_agreement": argmax_matches / len(cases),
        "mean_abs_probability_delta": sum(deltas) / len(deltas),
        "max_abs_probability_delta": max(deltas),
        "high_confidence_argmax_disagreements": high_confidence_argmax_disagreements,
        "per_profile": per_profile,
        "case_results": output_cases,
    }
    args.output.write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(json.dumps({k: v for k, v in report.items() if k != "case_results"}, indent=2, ensure_ascii=False))


if __name__ == "__main__":
    main()
