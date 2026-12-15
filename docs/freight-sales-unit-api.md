# 客户商品运费分单位接口

本文件记录客户商品运费按「客户 × 商品 × 实际销售单位」维护的后端约定。金额均为整数分，单位 ID 来自智邦商品销售单位字典。

## 规则端点

- `GET /api/admin/freight?customer_id=&product_id=&unit_id=&offset=`：分页返回 `rates` 和前后页偏移。每条规则包含 `customer_id`、`product_id`、`unit_id`、`unit_name`、`unit_cents`、`revision`，档案名称可空。
- `PUT /api/admin/freight/{customer_id}/{product_id}/{unit_id}`：请求 `{"unit_cents":整数分,"expected_revision":版本或 null}`。新增时基线为 `null`，修改时传读取到的 `revision`。成功返回完整规则行。
- `DELETE /api/admin/freight/{customer_id}/{product_id}/{unit_id}?expected_revision=正整数`：删除后返回 204。

单条写入在同一事务内先核对 `revision`，再写规则并读回；版本不一致返回 409。客户、商品和 `unit_id` 必须能由当前智邦目录解析，否则返回 400，不写无单位规则。

## 手填记录与采纳

- `GET /api/admin/freight/manual?customer_id=&product_id=&unit_id=&offset=`：每条记录包含 `unit_id`、`unit_name`、`unit_cents`、`quantity`，以及该坐标当前规则的 `current_revision`（没有规则时为 `null`）。
- `POST /api/admin/freight/manual/{id}/adopt`：请求 `{"expected_revision":手填行 current_revision}`。采纳以手填记录的单位和金额新增或更新规则，并再次核对基线。
- 迁移前的手填记录 `unit_id` 为 `null`，用于历史单据回看，不能采纳；升级后的新订单会记录实际销售单位。

## 联合保存

`PUT /api/admin/customer-policies/{customer_id}` 的运费段为数组：

```json
{
  "product_id": 1,
  "freights": [
    {"unit_id": 7, "expected_revision": null, "expected_unit_cents": null, "unit_cents": 125},
    {"unit_id": 6, "expected_revision": 3, "expected_unit_cents": 100, "unit_cents": 120}
  ]
}
```

- 每次可提交同一商品多个单位；数组内 `unit_id` 不得重复。
- `expected_revision` 与 `expected_unit_cents` 同时为 `null` 表示新增，否则分别核对当前审计版本和金额。
- 校验、写入和读回在同一事务；任一单位基线或写入失败时整批回滚，错误路径为 `freights.0` 等。
- 响应 `freights` 为本次写入的规则数组，每项含 `customer_id`、`product_id`、`unit_id`、`unit_cents`、`revision`；未提交运费时该字段省略。

## 独立 CSV 导入

表头固定为：

```text
customer_code,customer_name,product_code,product_name,unit_name,unit_price
```

- 客户和商品各有编号、名称两列，可只填一组，两组都填必须指向同一档案。
- `unit_name` 必须是该商品档案中的具体销售单位名称，不接受「全部单位」、默认单位占位或其它商品单位。
- 同一文件内相同客户、商品、单位只能出现一次；不同单位可以分别填写不同金额。
- `POST /api/admin/freight/import/preview` 请求 `{"content":CSV文本,"overwrite":布尔}`，返回 `rows`、`summary` 和 `preview_token`。有错误行时不返回可用 token。
- `POST /api/admin/freight/import/confirm` 请求 `{"content":...,"overwrite":...,"preview_token":...}`。确认重新解析并核对档案、单位、基线版本和覆盖选项；任一错误、文件变化或规则变化都整批拒绝，不写部分行。

## 联合导入模板

联合政策 Excel/CSV 仍使用「销售单位」列。填写运费时必须指定该商品的具体销售单位。同一客户、商品、单位重复且金额相同合并为一次写入，金额不同报错。预检 `new_state` 带 `unit_id` 和 `unit_cents`，确认沿用批次预检凭证。

## 计价与历史

- 试算按订单行实际 `unit_id` 精确匹配运费；同品多个单位各自计价，不跨单位、不按换算比例折算。
- 手填值含 `0` 优先；清空手填或切换单位后重新按该单位规则，无规则按 0。
- 自动搭赠和手工赠送按赠品商品的实际单位取规则。
- 订单快照冻结商品、赠品各行 `unit_id`、运费金额和手填留痕。退回重提时按修改后的行重新试算，审核与合同外发按已提交的快照取值。
- 订单总额和智邦合同金额仍只含商品应收，运费在 `freight_cents` 单独保存并写入合同「运费参考」。

## 迁移与兼容

迁移 `0025_freight_sales_units.sql` 将旧商品级规则整表保留为 `legacy_customer_product_freight`，不复制、不推断单位，也不参与列表、导入或计价。原审计表保留，并增加可空的 `unit_id`；旧手填记录保留但不可采纳。新规则表主键为 `(customer_id, product_id, unit_id)`，新审计触发器记录单位。

部署时先迁数据库再启动新后端；回滚需恢复到迁移前数据库备份，并把依赖 `freights` 和单位路径的前端一并回退。
