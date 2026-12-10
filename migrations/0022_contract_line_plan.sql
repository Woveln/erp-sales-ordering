-- 合同写入冻结逐行计划：与 submitted_payload 同事务写入、同条件清除。
-- 旧记录（submitted_payload 已有而本列为 NULL）按定稿兼容规则从冻结报文重建，不猜写。
ALTER TABLE contract_exports ADD COLUMN submitted_line_plan TEXT;
