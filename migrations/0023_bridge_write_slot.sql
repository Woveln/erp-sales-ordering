-- Bridge 一次写槽与人工确认来源：
-- * bridge_attempt 记录本订单唯一一次明细补写的目标远端 Id、行 Id 与状态
--   （pending/done/uncertain）。失败、断线或重启都不清槽，重试时先回读核对，
--   绝不重发整批明细（定稿 §2「已有桥接尝试」与 §4 单次写槽）。
-- * manual_confirm_origin 记录人工确认关联时的订单状态（pending/approved），
--   用于区分「审核时人工确认」与「审核后补关联」。
ALTER TABLE contract_exports ADD COLUMN bridge_attempt TEXT;
ALTER TABLE contract_exports ADD COLUMN manual_confirm_origin TEXT;
