# 客户商品运费主单位接口

本文件记录客户商品运费按「客户 × 商品采购主单位」维护的后端约定。金额均为整数分，销售单位 ID 来自智邦商品销售单位字典；按销售单位手填的运费会依订单冻结的数量组比例精确折算成主单位费率。

## 规则端点

- `GET /api/admin/freight?customer_id=&product_id=&offset=`：分页返回 `rates` 和前后页偏移。每条规则包含 `customer_id`、`product_id`、`unit_cents`、`revision`，档案名称可空。旧 `unit_id` 筛选返回 400。
- `PUT /api/admin/freight/{customer_id}/{product_id}`：请求 `{"unit_cents":整数分,"expected_revision":版本或 null}`。新增时基线为 `null`，修改时传读取到的 `revision`。成功返回完整规则行。
- `DELETE /api/admin/freight/{customer_id}/{product_id}?expected_revision=正整数`：删除后返回 204。

单条写入在同一事务内先核对 `revision`，再写规则并读回；版本不一致返回 409。客户和商品必须能由当前智邦目录解析，否则返回 400。

## 手填记录与采纳

- `GET /api/admin/freight/manual?customer_id=&product_id=&offset=`：每条记录包含原销售 `unit_id`、`unit_name`、手填 `unit_cents`、`quantity`，折算主单位依据 `policy_quantity`，以及该客户商品规则的 `current_revision`（没有规则时为 `null`）。
- `POST /api/admin/freight/manual/{id}/adopt`：请求 `{"expected_revision":手填行 current_revision,"unit_cents":确认的主单位金额分}`。用手填记录中冻结的比例预填精确主单位金额，人工确认后更新客户商品主单位规则，并再次核对基线。
- 迁移前的手填记录 `unit_id` 为 `null`，用于历史单据回看，不能采纳；升级后的新订单会记录实际销售单位。

## 联合保存

`PUT /api/admin/customer-policies/{customer_id}` 的运费段为数组：

```json
{
  "product_id": 1,
  "freights": [
    {"expected_revision": null, "expected_unit_cents": null, "unit_cents": 125}
  ]
}
```

- 每次每商品提交一条主单位默认费率。
- `expected_revision` 与 `expected_unit_cents` 同时为 `null` 表示新增，否则分别核对当前审计版本和金额。
- 校验、写入和读回在同一事务；基线或写入失败时整批回滚，错误路径为 `freights.0` 等。
- 响应 `freights` 为本次写入的规则数组，每项含 `customer_id`、`product_id`、`unit_cents`、`revision`；未提交运费时该字段省略。

## 独立 CSV 导入

表头固定为：

```text
customer_code,customer_name,product_code,product_name,unit_name,unit_price
```

- 客户和商品各有编号、名称两列，可只填一组，两组都填必须指向同一档案。
- `unit_name` 为历史兼容列，当前主单位模型忽略其维度。
- 同一文件内相同客户、商品只能出现一次；重复项按主单位坐标判断。
- `POST /api/admin/freight/import/preview` 请求 `{"content":CSV文本,"overwrite":布尔}`，返回 `rows`、`summary` 和 `preview_token`。有错误行时不返回可用 token。
- `POST /api/admin/freight/import/confirm` 请求 `{"content":...,"overwrite":...,"preview_token":...}`。确认重新解析并核对档案、单位、基线版本和覆盖选项；任一错误、文件变化或规则变化都整批拒绝，不写部分行。

## 联合导入模板

联合政策 Excel/CSV 为兼容旧模板仍使用「销售单位」列。运费按该商品主单位解释，不按销售单位分出独立费率。同一客户商品重复且金额相同合并为一次写入，金额不同报错。预检 `new_state` 带 `unit_cents`，确认沿用批次预检凭证。

## 计价与历史

- 规则按客户与商品主单位保存，试算将订单行实际单位数量精确换算到商品主单位后计费。
- 正常销售行的手填值含 `0` 优先；订单成功保存时按该行冻结数量组比例换算为主单位费率并更新默认规则。不能精确到分的换算会拒绝提交。
- 同一商品多条正常行的有效主单位费率不一致时拒绝试算，要求先统一。
- 自动搭赠使用触发搭赠的正常销售商品费率，并按赠品主单位数量计费；手工赠送仍使用赠品商品自己的默认费率。
- 历史订单与审核/合同外发均使用原始快照。
- 订单快照冻结商品、赠品各行 `unit_id`、运费金额和手填留痕。退回重提时按修改后的行重新试算，审核与合同外发按已提交的快照取值。
- 订单总额和智邦合同金额仍只含商品应收，运费在 `freight_cents` 单独保存并写入合同「运费参考」。

## 迁移与兼容

迁移 `0025_freight_sales_units.sql` 将旧商品级规则整表保留为 `legacy_customer_product_freight`，不复制、不推断单位，也不参与列表、导入或计价。迁移 `0028` 将新规则定为 `(customer_id, product_id)` 主单位坐标。原审计表保留；旧手填记录保留但不可采纳。

部署时先迁数据库再启动新后端；回滚需恢复到迁移前数据库备份，并把依赖新运费 API 与主单位行为的前端一并回退。
