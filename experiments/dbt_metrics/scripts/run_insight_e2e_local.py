#!/usr/bin/env python3
"""Worker step of the insight_day end-to-end check (see run_insight_e2e_local.sh).

Reuses the disposable-PostgreSQL tenant fixture of run_insight_worker_local.py,
inserts the receipt the Go writer exported (INSIGHT_E2E_DIR/receipt.json),
runs the real worker and exports the published result to result.json. The hash
the Go side computed must equal the hash the worker published under.
"""

import json
import os
from pathlib import Path

import insight_day_cases
import run_insight_worker_local as local

DIR = Path(os.environ["INSIGHT_E2E_DIR"])


def scenario(sql, require_status, worker_source, *_):
    receipt = json.loads((DIR / "receipt.json").read_text())
    inputs = receipt["inputs"]
    sql(insight_day_cases.insert_receipt_sql(insight_day_cases.sql_literal(inputs)))
    stored = sql(f"select input_hash from hdbt_decision_inputs where metric='insight_day' and inputs={insight_day_cases.sql_literal(inputs)}::jsonb")
    assert stored == receipt["hash"], f"hash differs: sql {stored} vs Go {receipt['hash']}"
    require_status("published")
    require_status("idle")
    out = sql(f"select result from hdbt_decision_results where metric='insight_day' and input_hash='{receipt['hash']}'")
    assert out, "the worker did not publish a result for the Go receipt"
    result = json.loads(out)
    assert result["schema"] == "insight_day/1" and result["policy_rev"] == inputs["policy_rev"], result.get("policy_rev")
    assert result["verdict"]["state"] == "ready" and len(result["monitor"]) == 6, result["verdict"]
    assert any(f["finding_key"].startswith("hrv") for f in result["findings"]), result["findings"]
    (DIR / "result.json").write_text(json.dumps({"hash": receipt["hash"], "date": receipt["date"], "result": result}))
    print("worker published", receipt["hash"][:12], "findings", [f["finding_key"] for f in result["findings"]])


insight_day_cases.worker_scenarios = scenario
local.insight_day_cases = insight_day_cases
if __name__ == "__main__":
    local.main()
