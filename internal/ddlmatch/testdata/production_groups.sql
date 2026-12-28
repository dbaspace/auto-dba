ALTER TABLE tbl_campaign_customer_account_detail
    ADD COLUMN IF NOT EXISTS remaining_times integer NOT NULL DEFAULT -1;
COMMENT ON COLUMN tbl_campaign_customer_account_detail.remaining_times IS '抽奖发放剩余可用次数，-1 为未按明细追踪，0 为已用尽或已清零';
ALTER TABLE tbl_marketing_campaign_join_record
    ADD COLUMN IF NOT EXISTS grant_source_type integer NOT NULL DEFAULT -1,
    ADD COLUMN IF NOT EXISTS grant_detail_id bigint NOT NULL DEFAULT 0;
COMMENT ON COLUMN tbl_marketing_campaign_join_record.grant_source_type IS '抽奖机会原始来源，-1 为无来源记录，0 为历史余额';
COMMENT ON COLUMN tbl_marketing_campaign_join_record.grant_detail_id IS '抽奖机会原发放明细 ID，0 为无关联明细';

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_campaign_join_1_grant_source
    ON tbl_marketing_campaign_join_record_1 (corporation_id, campaign_id, grant_source_type, id DESC)
    WHERE grant_source_type >= 0 AND is_archived = false;
