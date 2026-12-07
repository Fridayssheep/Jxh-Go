-- Plugin enablement and per-scope settings. Plugin manifests are discovered from
-- the filesystem; this table only stores admin decisions and per-group state.
CREATE TABLE `plugin_settings` (
  `plugin_id` varchar(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `scope_type` varchar(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `group_id` bigint DEFAULT NULL,
  `scope_key` bigint GENERATED ALWAYS AS (coalesce(`group_id`, 0)) STORED,
  `enabled` tinyint(1) NOT NULL,
  `settings_json` json NOT NULL,
  `revision` bigint unsigned NOT NULL DEFAULT '1',
  `updated_by_type` varchar(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  `updated_by_user_id` varchar(64) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL,
  `updated_by_qq_user_id` varchar(32) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL,
  `updated_by_display_name` varchar(100) NOT NULL,
  `updated_by_role` varchar(32) CHARACTER SET ascii COLLATE ascii_bin DEFAULT NULL,
  `created_at` datetime(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  `updated_at` datetime(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (`plugin_id`, `scope_type`, `scope_key`),
  KEY `idx_plugin_settings_group` (`group_id`, `plugin_id`),
  CONSTRAINT `chk_plugin_settings_scope` CHECK (((`scope_type` = _ascii'global') and (`group_id` is null)) or ((`scope_type` = _ascii'group') and (`group_id` is not null) and (`group_id` > 0))),
  CONSTRAINT `chk_plugin_settings_revision` CHECK ((`revision` >= 1))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
