-- Run with SQL_JOB_DB_USER=aggregator.
-- Wait for in-flight recounts before taking the snapshot. Reads can continue.
LOCK TABLE account_advisory IN EXCLUSIVE MODE;

CREATE TEMP TABLE current_account_advisory_counts ON COMMIT DROP AS
SELECT sa.rh_account_id, si.workspace_id, sa.advisory_id,
       count(*) FILTER (WHERE sa.status_id = 0) AS systems_installable,
       count(*) AS systems_applicable,
       statement_timestamp() AS updated
FROM system_advisories sa
JOIN system_inventory si ON si.rh_account_id = sa.rh_account_id AND si.id = sa.system_id
WHERE si.stale = FALSE
GROUP BY sa.rh_account_id, si.workspace_id, sa.advisory_id;

-- Insert before deleting obsolete rows so the notification trigger can still
-- inherit the notification timestamp from another workspace.
INSERT INTO account_advisory (rh_account_id, workspace_id, advisory_id,
                              systems_installable, systems_applicable, updated)
SELECT c.rh_account_id, c.workspace_id, c.advisory_id,
       c.systems_installable, c.systems_applicable, c.updated
FROM current_account_advisory_counts c
LEFT JOIN account_advisory aa USING (rh_account_id, workspace_id, advisory_id)
WHERE c.systems_installable IS DISTINCT FROM aa.systems_installable
   OR c.systems_applicable IS DISTINCT FROM aa.systems_applicable
ON CONFLICT (rh_account_id, workspace_id, advisory_id) DO UPDATE
SET systems_installable = EXCLUDED.systems_installable,
    systems_applicable = EXCLUDED.systems_applicable,
    updated = EXCLUDED.updated;

DELETE FROM account_advisory aa
WHERE NOT EXISTS (
    SELECT 1 FROM current_account_advisory_counts c
    WHERE c.rh_account_id = aa.rh_account_id
      AND c.workspace_id = aa.workspace_id
      AND c.advisory_id = aa.advisory_id
);
