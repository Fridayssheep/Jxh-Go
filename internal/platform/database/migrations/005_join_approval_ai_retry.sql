-- Bounded automatic retries for AI parsing and automatic review. The policy
-- switch only governs retries; manual retries always bypass it.
ALTER TABLE group_join_policies
  ADD COLUMN ai_retry_enabled tinyint(1) NOT NULL DEFAULT '0' COMMENT 'AI 解析与自动审核自动重试开关' AFTER auto_reject,
  ADD COLUMN ai_retry_max_attempts int unsigned NOT NULL DEFAULT '3' COMMENT '自动重试次数上限（不含首次尝试）' AFTER ai_retry_enabled;

ALTER TABLE group_join_policies
  ADD CONSTRAINT chk_group_join_policies_ai_retry_max CHECK (ai_retry_max_attempts between 1 and 10);

ALTER TABLE group_join_requests
  ADD COLUMN ai_parse_retries int unsigned NOT NULL DEFAULT '0' COMMENT 'AI 解析自动重试次数' AFTER ai_parsed_at,
  ADD COLUMN ai_parse_retry_after datetime(3) DEFAULT NULL COMMENT 'AI 解析下次自动重试时间' AFTER ai_parse_retries,
  ADD COLUMN auto_review_retries int unsigned NOT NULL DEFAULT '0' COMMENT '自动审核自动重试次数' AFTER ai_parse_retry_after,
  ADD COLUMN auto_review_retry_after datetime(3) DEFAULT NULL COMMENT '自动审核下次自动重试时间' AFTER auto_review_retries,
  ADD COLUMN auto_review_paused tinyint(1) NOT NULL DEFAULT '0' COMMENT '自动审核重试已暂停' AFTER auto_review_retry_after;

ALTER TABLE group_join_requests
  ADD KEY idx_group_join_requests_ai_parse_retry (ai_parse_status, ai_parse_retry_after),
  ADD KEY idx_group_join_requests_auto_review_retry (decision_status, auto_review_paused, auto_review_retry_after);
