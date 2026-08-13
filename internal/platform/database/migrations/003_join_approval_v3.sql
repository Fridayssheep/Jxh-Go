-- Rule v3 replaces low-confidence rejection with a backend-calculated strict
-- majority of explicitly conflicting evidence. A separate state row gives the
-- new worker its own activation boundary and idempotency namespace.
INSERT INTO join_approval_rule_state
  (rule_version, status, evidence_version, activated_at, rebuilt_at, last_error_code, revision)
VALUES (3, 'building', 0, NULL, NULL, NULL, 1)
ON DUPLICATE KEY UPDATE rule_version = rule_version;
