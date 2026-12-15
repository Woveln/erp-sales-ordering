# 覆盖矩阵（由 run.mjs --write-matrix 生成，勿手改）

基线路由 93 条；场景级 93 条；其余由未登录探针逐条比对（状态码+归一化体）。

| 方法 | 路径 | guard | 覆盖场景 | 级别 |
|---|---|---|---|---|
| GET | `/api/health` | public | health-session | 场景 |
| POST | `/api/auth/login` | public | health-session | 场景 |
| GET | `/api/auth/session` | authenticated | health-session | 场景 |
| POST | `/api/auth/logout` | authenticated | health-session | 场景 |
| GET | `/api/manual` | authenticated | catalog-reads | 场景 |
| GET | `/manual` | public | manual-static | 场景 |
| GET | `/manual/` | public | manual-static | 场景 |
| GET | `/manual/{*filename}` | public | manual-static | 场景 |
| GET | `/api/price-schemes` | authenticated | catalog-reads | 场景 |
| POST | `/api/price-schemes/refresh` | admin | price-schemes | 场景 |
| GET | `/api/admin/rules` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/zhibang-settings` | admin | personnel-settings | 场景 |
| PUT | `/api/admin/zhibang-settings` | admin | personnel-settings | 场景 |
| POST | `/api/admin/zhibang-settings/test` | admin | personnel-settings | 场景 |
| GET | `/api/personnel/accounts` | admin | personnel-settings | 场景 |
| POST | `/api/personnel/accounts` | admin | personnel-settings | 场景 |
| DELETE | `/api/personnel/accounts/{username}` | admin | personnel-settings | 场景 |
| POST | `/api/personnel/accounts/{username}/password` | admin | personnel-settings | 场景 |
| GET | `/api/admin/members` | admin | personnel-settings | 场景 |
| POST | `/api/admin/members` | admin | personnel-settings | 场景 |
| DELETE | `/api/admin/members` | admin | personnel-settings | 场景 |
| GET | `/api/admin/zhibang-settings/advanced` | admin | personnel-settings | 场景 |
| PUT | `/api/admin/zhibang-settings/advanced` | admin | personnel-settings | 场景 |
| GET | `/api/admin/default-rules` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/freight` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/freight/manual` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/freight/manual/{id}/adopt` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/freight/import/template` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/freight/import/preview` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/freight/import/confirm` | admin | money-rules-admin | 场景 |
| PUT | `/api/admin/freight/{customer_id}/{product_id}` | admin | money-rules-admin | 场景 |
| DELETE | `/api/admin/freight/{customer_id}/{product_id}` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/default-rules/category` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/default-rules/product/{product_id}` | admin | money-rules-admin | 场景 |
| DELETE | `/api/admin/default-rules/product/{product_id}` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/rules/{customer_id}/{product_id}` | admin | money-rules-admin | 场景 |
| DELETE | `/api/admin/rules/{customer_id}/{product_id}` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/rebate-types` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/rebate-types` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/rebate-rules` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/rebate-rules` | admin | money-rules-admin | 场景 |
| DELETE | `/api/admin/rebate-rules/{id}` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/gift-rules` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/gift-rules` | admin | money-rules-admin | 场景 |
| DELETE | `/api/admin/gift-rules/{id}` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/customer-policies/{customer_id}` | admin | money-rules-admin | 场景 |
| PUT | `/api/admin/customer-policies/{customer_id}` | admin | money-rules-admin | 场景 |
| GET | `/api/admin/rebate-policies` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/rebate-policies/{customer_id}/{product_id}/{kind}` | admin | money-rules-admin | 场景 |
| DELETE | `/api/admin/rebate-policies/{customer_id}/{product_id}/{kind}` | admin | money-rules-admin | 场景 |
| POST | `/api/admin/policy-import/{kind}` | admin | policy-import | 场景 |
| POST | `/api/admin/policy-import/{kind}/preview` | admin | policy-import | 场景 |
| GET | `/api/admin/policy-import/customer-policies/template.xlsx` | admin | policy-import | 场景 |
| POST | `/api/admin/policy-import/customer-policies/parse-xlsx` | admin | policy-import | 场景 |
| GET | `/api/admin/policy-import/customer-policies/template` | admin | policy-import | 场景 |
| POST | `/api/admin/policy-import/{kind}/confirm` | admin | policy-import | 场景 |
| GET | `/api/admin/policy-import/{kind}/batches/{batch_id}` | admin | policy-import | 场景 |
| POST | `/api/admin/policy-import/{kind}/batches/{batch_id}/close` | admin | policy-import | 场景 |
| GET | `/api/customers` | authenticated | catalog-reads | 场景 |
| GET | `/api/products` | authenticated | catalog-reads | 场景 |
| GET | `/api/products/units` | authenticated | units-mirror | 场景 |
| GET | `/api/catalog` | authenticated | catalog-reads | 场景 |
| POST | `/api/quote` | staff-or-admin | quote-basic | 场景 |
| GET | `/api/invoice-options` | authenticated | catalog-reads | 场景 |
| GET | `/api/business-type-options` | authenticated | catalog-reads | 场景 |
| GET | `/api/logistics-companies` | authenticated | catalog-reads | 场景 |
| GET | `/api/rebate-types` | authenticated | catalog-reads | 场景 |
| POST | `/api/sales-contracts` | staff-or-admin | contract-write | 场景 |
| GET | `/api/order-drafts` | staff-or-admin | draft-lifecycle | 场景 |
| GET | `/api/order-drafts/{id}` | staff-or-admin | draft-lifecycle | 场景 |
| PUT | `/api/order-drafts/{id}` | staff-or-admin | draft-lifecycle | 场景 |
| DELETE | `/api/order-drafts/{id}/{revision}` | staff-or-admin | draft-lifecycle | 场景 |
| GET | `/api/orders` | authenticated | reports-exports | 场景 |
| POST | `/api/orders` | staff-or-admin | quote-basic | 场景 |
| GET | `/api/orders/export` | authenticated | reports-exports | 场景 |
| GET | `/api/orders/{id}` | authenticated | order-lifecycle | 场景 |
| DELETE | `/api/orders/{id}` | authenticated | order-lifecycle | 场景 |
| GET | `/api/orders/{id}/fulfillment` | authenticated | order-lifecycle | 场景 |
| POST | `/api/orders/{id}/fulfillment` | authenticated | order-lifecycle | 场景 |
| POST | `/api/orders/{id}/fulfillment/refresh-shipment` | authenticated | order-lifecycle | 场景 |
| POST | `/api/orders/{id}/actions` | authenticated | order-lifecycle | 场景 |
| POST | `/api/orders/{id}/resubmit` | authenticated | order-lifecycle | 场景 |
| GET | `/api/orders/{id}/contract-preview` | authenticated | contract-write | 场景 |
| GET | `/api/orders/{id}/contract-lookup` | authenticated | contract-write | 场景 |
| POST | `/api/orders/{id}/contract-submit` | staff-or-admin | contract-write | 场景 |
| POST | `/api/orders/{id}/contract-link` | authenticated | contract-write | 场景 |
| GET | `/api/gifts` | authenticated | reports-exports | 场景 |
| GET | `/api/gifts/export` | authenticated | reports-exports | 场景 |
| GET | `/api/reports/gifts` | authenticated | reports-exports | 场景 |
| GET | `/api/reports/gifts/export` | authenticated | reports-exports | 场景 |
| GET | `/api/rebates` | authenticated | reports-exports | 场景 |
| GET | `/api/rebates/export` | authenticated | reports-exports | 场景 |
| GET | `/api/month-end/export` | authenticated | reports-exports | 场景 |

## 场景清单

- PASS `health-session`
- PASS `unauth-probe`
- PASS `catalog-reads`
- PASS `manual-static`
- PASS `quote-basic`
- PASS `units-mirror`
- PASS `draft-lifecycle`
- PASS `order-lifecycle`
- PASS `money-rules-admin`
- PASS `policy-import`
- PASS `personnel-settings`
- PASS `contract-write`
- PASS `bridge-retry-drop`
- PASS `reports-exports`
- PASS `price-schemes`
- PASS `legacy-db-migration`
