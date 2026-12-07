CREATE TABLE IF NOT EXISTS hdbt_decision_inputs (
    metric text NOT NULL,
    decision_key text NOT NULL,
    input_hash text NOT NULL,
    captured_at timestamptz NOT NULL,
    formula_version integer NOT NULL,
    inputs jsonb NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (metric, decision_key, input_hash)
);

CREATE TABLE IF NOT EXISTS hdbt_i_decisions (
    metric text NOT NULL,
    decision_key text NOT NULL,
    input_hash text NOT NULL,
    PRIMARY KEY (metric, decision_key, input_hash)
);
CREATE TABLE IF NOT EXISTS hdbt_decision_results (
    metric text NOT NULL,
    decision_key text NOT NULL,
    input_hash text NOT NULL,
    formula_version integer NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (metric, decision_key, input_hash)
);

CREATE TABLE IF NOT EXISTS hdbt_decision_queue (
    metric text NOT NULL,
    decision_key text NOT NULL,
    input_hash text NOT NULL,
    blocked_reason text,
    PRIMARY KEY (metric, decision_key, input_hash),
    FOREIGN KEY (metric, decision_key, input_hash)
        REFERENCES hdbt_decision_inputs(metric, decision_key, input_hash) ON DELETE CASCADE
);

ALTER TABLE hdbt_decision_queue ADD COLUMN IF NOT EXISTS blocked_reason text;

CREATE OR REPLACE FUNCTION hdbt_enqueue_decision() RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path=pg_catalog AS $$
BEGIN
    EXECUTE format('insert into %I.hdbt_decision_queue (metric,decision_key,input_hash) values ($1,$2,$3) on conflict do nothing',TG_TABLE_SCHEMA)
        USING NEW.metric,NEW.decision_key,NEW.input_hash;
    RETURN NULL;
END
$$;
REVOKE ALL ON FUNCTION hdbt_enqueue_decision() FROM PUBLIC;
CREATE OR REPLACE TRIGGER hdbt_enqueue_decision
AFTER INSERT ON hdbt_decision_inputs FOR EACH ROW
WHEN (NEW.metric IN ('energy_bank','readiness','today_decision','insight_day'))
EXECUTE FUNCTION hdbt_enqueue_decision();

-- Contract v30: the trigger filters by decision metric NAME and accepts any
-- formula version. The same journal also holds archive receipts of other
-- metrics (wake_segments, wake_confirmation, personal_baseline, ...) that must
-- never be queued. Which versions are computed is decided by the release code
-- (SUPPORTED_FORMULAS in tenant_aggregate_worker.py), not by rows in the
-- database: the worker marks a queued receipt of an unsupported version
-- blocked_reason='unsupported_formula'. Keep the metric list in sync with
-- hdbtDecisionMetrics in hdbt_contract.go.

-- insight_day/1 receipts carry result '{"authority":"dbt"}': dbt is the only
-- calculator, so the worker checks the integrity of its result instead of
-- comparing it with a reference. Go never computes this decision.

-- This migration runs during provisioning or stopped-service upgrades. The
-- backfill intentionally keeps the exact pairs queued before v30: it never
-- queues archive receipts of later formula versions.
INSERT INTO hdbt_decision_queue(metric,decision_key,input_hash)
SELECT j.metric,j.decision_key,j.input_hash FROM hdbt_decision_inputs j
WHERE (j.metric,j.formula_version) IN (('energy_bank',4),('readiness',3),('today_decision',1),('insight_day',1))
  AND NOT EXISTS (SELECT FROM hdbt_decision_results r
      WHERE (r.metric,r.decision_key,r.input_hash)=(j.metric,j.decision_key,j.input_hash))
ON CONFLICT DO NOTHING;
