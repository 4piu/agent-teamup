-- Report grants are removed. Migration 0009 created the table and its index
-- for evidence-only reports, but no code ever issued a grant, so the table is
-- empty. Nothing else (columns, triggers) existed only for grants.
DROP INDEX report_grants_by_admission;
DROP TABLE report_grants;
