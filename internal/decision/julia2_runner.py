#!/usr/bin/env python3
"""Julia 2 inference runner for AKES Decision Service.

Communicates over stdio using line-delimited JSON (NDJSON).
Supported commands:
- {"cmd": "ping", "req_id": "..."} -> {"status": "ok", "req_id": "..."}
- {"cmd": "decide", "req_id": "...", "items": [...]} -> {"status": "ok", "req_id": "...", "results": [...]}
- {"cmd": "stop", "req_id": "..."} -> {"status": "ok", "req_id": "..."} and exits cleanly.
"""
import sys
import os
import json
import argparse
import traceback

def parse_args():
    parser = argparse.ArgumentParser(description="Julia 2 AKES Runner")
    parser.add_argument("--model-dir", required=True, help="Path to Julia 2 model directory")
    parser.add_argument("--precision", default="int8", choices=["int8", "int4", "bf16"], help="Model precision")
    parser.add_argument("--device", default="cpu", help="Compute device (cpu, cuda)")
    parser.add_argument("--threads", type=int, default=4, help="CPU threads")
    parser.add_argument("--runtime-dir", default="", help="Optional path to custom runtime directory")
    return parser.parse_args()

def main():
    args = parse_args()

    # Determine runtime import path
    if args.runtime_dir and os.path.isdir(args.runtime_dir):
        sys.path.insert(0, args.runtime_dir)
    else:
        model_runtime = os.path.join(args.model_dir, "runtime")
        if os.path.isdir(model_runtime):
            sys.path.insert(0, model_runtime)

    try:
        from julia2 import Runtime
    except ImportError as e:
        sys.stderr.write(f"FATAL: failed to import julia2 runtime: {e}\n")
        sys.stderr.flush()
        print(json.dumps({"status": "error", "error": f"import julia2: {e}"}), flush=True)
        sys.exit(1)

    try:
        rt = Runtime(
            args.model_dir,
            precision=args.precision,
            device=args.device,
            threads=args.threads,
            modalities=("text",)
        )
    except Exception as e:
        sys.stderr.write(f"FATAL: failed to initialize Julia 2 runtime: {e}\n{traceback.format_exc()}\n")
        sys.stderr.flush()
        print(json.dumps({"status": "error", "error": f"init runtime: {e}"}), flush=True)
        sys.exit(1)

    # Signal ready to parent process
    print(json.dumps({"status": "ready", "precision": args.precision}), flush=True)

    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        req_id = ""
        try:
            req = json.loads(line)
            cmd = req.get("cmd")
            req_id = req.get("req_id", "")

            if cmd == "ping":
                print(json.dumps({"status": "ok", "req_id": req_id}), flush=True)
            elif cmd == "stop":
                print(json.dumps({"status": "ok", "req_id": req_id}), flush=True)
                break
            elif cmd == "decide":
                items = req.get("items", [])
                if not items:
                    print(json.dumps({"status": "ok", "req_id": req_id, "results": []}), flush=True)
                    continue

                # Group items by state to leverage shared state encoding across multiple questions
                state_groups = {}
                for item in items:
                    item_id = item["id"]
                    candidates = item.get("candidates", [])
                    crit = {}
                    for c in candidates:
                        cid = c.get("id") or c.get("ID") or ""
                        cdesc = c.get("description") or c.get("Description") or cid
                        crit[cid] = cdesc
                    q = {
                        "type": "choice",
                        "instructions": item.get("question", ""),
                        "criteria": crit
                    }
                    st = item.get("state", "")
                    if st not in state_groups:
                        state_groups[st] = []
                    state_groups[st].append((item_id, q))

                batch = []
                for st, q_list in state_groups.items():
                    q_dict = {qid: q for qid, q in q_list}
                    batch.append({
                        "state": st,
                        "questions": q_dict
                    })

                use_shared = True if any(len(q_list) > 1 for q_list in state_groups.values()) else "auto"
                raw_res = rt.predict_batch(batch, shared=use_shared)

                results_map = {}
                for ri, (st, q_list) in enumerate(state_groups.items()):
                    ans_dict = raw_res[ri].get("answers", {})
                    for qid, _ in q_list:
                        ans = ans_dict.get(qid, {})
                        choice = ans.get("choice", "")
                        confidence = float(ans.get("confidence", 0.0))
                        raw_probs = ans.get("probabilities", {})
                        scores = {k: float(v) for k, v in raw_probs.items()}
                        results_map[qid] = {
                            "id": qid,
                            "choice": choice,
                            "confidence": confidence,
                            "scores": scores
                        }

                results = [results_map[item["id"]] for item in items if item["id"] in results_map]
                print(json.dumps({"status": "ok", "req_id": req_id, "results": results}), flush=True)
            else:
                print(json.dumps({"status": "error", "req_id": req_id, "error": f"unknown command: {cmd}"}), flush=True)
        except Exception as e:
            err_msg = str(e)
            sys.stderr.write(f"ERROR: {err_msg}\n{traceback.format_exc()}\n")
            sys.stderr.flush()
            print(json.dumps({"status": "error", "req_id": req_id, "error": err_msg}), flush=True)

    sys.exit(0)

if __name__ == "__main__":
    main()
