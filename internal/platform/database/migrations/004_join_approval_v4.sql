-- Rule v4 requires an exact admission-roster name match before the AI major
-- judgement may approve an applicant. Its own state row creates a fresh
-- activation boundary and idempotency namespace for the stricter rule.
INSERT INTO join_approval_rule_state
  (rule_version, status, evidence_version, activated_at, rebuilt_at, last_error_code, revision)
VALUES (4, 'building', 0, NULL, NULL, NULL, 1)
ON DUPLICATE KEY UPDATE rule_version = rule_version;
