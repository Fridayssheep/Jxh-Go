-- Manual retries are version guarded; this table makes the Idempotency-Key
-- header meaningful by replaying the original result after a lost response.
CREATE TABLE IF NOT EXISTS `join_request_retry_operations` (
  `actor_id` varchar(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `idempotency_key` varchar(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `request_id` varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  `result_json` json NOT NULL,
  `created_at` datetime(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`actor_id`,`idempotency_key`,`request_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- Older code could leave a due time on requests whose group disabled retries or
-- whose retry budget was already exhausted. Nothing consumes those timestamps, so
-- clear them to stop the manager from rendering a retry plan that never runs.
UPDATE `group_join_requests` AS request
LEFT JOIN `group_join_policies` AS policy ON policy.`group_id` = request.`group_id`
SET request.`ai_parse_retry_after` = NULL
WHERE request.`ai_parse_status` = 'failed'
  AND (
    policy.`ai_retry_enabled` IS NULL OR
    policy.`ai_retry_enabled` = FALSE OR
    request.`ai_parse_retries` >= policy.`ai_retry_max_attempts`
  );
