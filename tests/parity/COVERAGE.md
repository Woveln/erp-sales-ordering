# 本地 Rust 自对照

运行 5e584f4b-dcd3-49be-b191-ad756fd7f77a，93 条方法及路径。— 表示该列未验证。

|方法和路径|匿名探针|成功|拒绝或无效输入|基线异常|
|---|---|---|---|---|
|GET `/api/health`|anonymous/200|anonymous/200|—|—|
|POST `/api/auth/login`|anonymous/422|anonymous/200|anonymous/401|—|
|GET `/api/auth/session`|anonymous/401|admin/200 local/200 customer/200 staff/200 finance/200 other/200 reset/200|anonymous/401 other/401|—|
|POST `/api/auth/logout`|anonymous/204|other/204|—|—|
|GET `/api/manual`|anonymous/401|staff/200 customer/200 local/200|—|—|
|GET `/manual`|anonymous/403|—|anonymous/403|—|
|GET `/manual/`|anonymous/403|—|anonymous/403|—|
|GET `/manual/{*filename}`|anonymous/403|—|anonymous/403|—|
|GET `/api/price-schemes`|anonymous/401|staff/200 local/200|customer/403|—|
|POST `/api/price-schemes/refresh`|anonymous/401|—|staff/403|local/502|
|GET `/api/admin/rules`|anonymous/401|—|staff/403|local/500|
|GET `/api/admin/zhibang-settings`|anonymous/401|local/200|—|—|
|PUT `/api/admin/zhibang-settings`|anonymous/401|—|—|—|
|POST `/api/admin/zhibang-settings/test`|anonymous/401|—|—|—|
|GET `/api/personnel/accounts`|anonymous/401|local/200|finance/403 staff/403|—|
|POST `/api/personnel/accounts`|anonymous/401|local/201|local/409|—|
|DELETE `/api/personnel/accounts/{username}`|anonymous/401|local/204|local/404|—|
|POST `/api/personnel/accounts/{username}/password`|anonymous/401|local/204|—|—|
|GET `/api/admin/members`|anonymous/401|local/200|—|—|
|POST `/api/admin/members`|anonymous/401|—|—|—|
|DELETE `/api/admin/members`|anonymous/401|—|—|—|
|GET `/api/admin/zhibang-settings/advanced`|anonymous/401|local/200|—|—|
|PUT `/api/admin/zhibang-settings/advanced`|anonymous/401|—|—|—|
|GET `/api/admin/default-rules`|anonymous/401|local/200|—|—|
|GET `/api/admin/freight`|anonymous/401|local/200|—|—|
|GET `/api/admin/freight/manual`|anonymous/401|local/200|—|—|
|POST `/api/admin/freight/manual/{id}/adopt`|anonymous/401|—|local/404|—|
|GET `/api/admin/freight/import/template`|anonymous/401|local/200|—|—|
|POST `/api/admin/freight/import/preview`|anonymous/401|—|local/400|—|
|POST `/api/admin/freight/import/confirm`|anonymous/401|—|—|—|
|PUT `/api/admin/freight/{customer_id}/{product_id}`|anonymous/401|local/200|local/400|—|
|DELETE `/api/admin/freight/{customer_id}/{product_id}`|anonymous/401|local/204|—|—|
|POST `/api/admin/default-rules/category`|anonymous/401|—|—|—|
|POST `/api/admin/default-rules/product/{product_id}`|anonymous/401|—|—|—|
|DELETE `/api/admin/default-rules/product/{product_id}`|anonymous/401|—|—|—|
|POST `/api/admin/rules/{customer_id}/{product_id}`|anonymous/401|—|—|—|
|DELETE `/api/admin/rules/{customer_id}/{product_id}`|anonymous/401|—|—|—|
|GET `/api/admin/rebate-types`|anonymous/401|local/200|—|—|
|POST `/api/admin/rebate-types`|anonymous/401|local/200|local/400|—|
|GET `/api/admin/rebate-rules`|anonymous/401|local/200|customer/403|—|
|POST `/api/admin/rebate-rules`|anonymous/401|local/200|—|—|
|DELETE `/api/admin/rebate-rules/{id}`|anonymous/401|local/204|—|—|
|GET `/api/admin/gift-rules`|anonymous/401|local/200|—|—|
|POST `/api/admin/gift-rules`|anonymous/401|admin/200 local/200|—|—|
|DELETE `/api/admin/gift-rules/{id}`|anonymous/401|local/204|—|—|
|GET `/api/admin/customer-policies/{customer_id}`|anonymous/401|local/200|—|—|
|PUT `/api/admin/customer-policies/{customer_id}`|anonymous/401|—|—|—|
|GET `/api/admin/rebate-policies`|anonymous/401|—|—|—|
|POST `/api/admin/rebate-policies/{customer_id}/{product_id}/{kind}`|anonymous/401|—|—|—|
|DELETE `/api/admin/rebate-policies/{customer_id}/{product_id}/{kind}`|anonymous/401|—|—|—|
|POST `/api/admin/policy-import/{kind}`|anonymous/401|—|—|—|
|POST `/api/admin/policy-import/{kind}/preview`|anonymous/401|local/200|local/409|—|
|GET `/api/admin/policy-import/customer-policies/template.xlsx`|anonymous/401|local/200|local/409|—|
|POST `/api/admin/policy-import/customer-policies/parse-xlsx`|anonymous/401|local/200|local/400 local/409|—|
|GET `/api/admin/policy-import/customer-policies/template`|anonymous/401|local/200|—|—|
|POST `/api/admin/policy-import/{kind}/confirm`|anonymous/401|local/200|local/409|—|
|GET `/api/admin/policy-import/{kind}/batches/{batch_id}`|anonymous/401|local/200|local/409 local/404|—|
|POST `/api/admin/policy-import/{kind}/batches/{batch_id}/close`|anonymous/401|local/200|local/409|—|
|GET `/api/customers`|anonymous/401|staff/200 customer/200 local/200|staff/400 customer/400 local/400|—|
|GET `/api/products`|anonymous/401|staff/200 customer/200 local/200|customer/404|—|
|GET `/api/products/units`|anonymous/401|staff/200 customer/200 local/200|—|—|
|GET `/api/catalog`|anonymous/401|staff/200 customer/200 local/200|staff/400 customer/403 customer/400 local/400|—|
|POST `/api/quote`|anonymous/401|admin/200 finance/200 staff/200 customer/200|staff/400|—|
|GET `/api/invoice-options`|anonymous/401|staff/200 customer/200 local/200|—|—|
|GET `/api/business-type-options`|anonymous/401|staff/200 local/200|customer/403|—|
|GET `/api/logistics-companies`|anonymous/401|staff/200 local/200|customer/403|—|
|GET `/api/rebate-types`|anonymous/401|staff/200 local/200|customer/403|—|
|POST `/api/sales-contracts`|anonymous/401|admin/200 finance/200 staff/200|finance/409|—|
|GET `/api/order-drafts`|anonymous/401|staff/200|customer/403|—|
|GET `/api/order-drafts/{id}`|anonymous/401|staff/200|local/404 staff/404|—|
|PUT `/api/order-drafts/{id}`|anonymous/401|staff/200|local/409 staff/409|—|
|DELETE `/api/order-drafts/{id}/{revision}`|anonymous/401|—|staff/409|—|
|GET `/api/orders`|anonymous/401|admin/200 customer/200|—|—|
|POST `/api/orders`|anonymous/401|admin/200 finance/200 staff/200|staff/409|—|
|GET `/api/orders/export`|anonymous/401|admin/200|customer/403|—|
|GET `/api/orders/{id}`|anonymous/401|admin/200 finance/200 staff/200 customer/200|other/404 staff/404|—|
|DELETE `/api/orders/{id}`|anonymous/401|local/200|—|—|
|GET `/api/orders/{id}/fulfillment`|anonymous/401|local/200 customer/200|—|—|
|POST `/api/orders/{id}/fulfillment`|anonymous/401|local/204|customer/403 local/409|—|
|POST `/api/orders/{id}/fulfillment/refresh-shipment`|anonymous/401|—|customer/403|—|
|POST `/api/orders/{id}/actions`|anonymous/401|admin/200 finance/200 local/200|finance/409 admin/409 staff/403 local/403 local/422 local/409|—|
|POST `/api/orders/{id}/resubmit`|anonymous/401|staff/200|staff/409|—|
|GET `/api/orders/{id}/contract-preview`|anonymous/401|admin/200|—|—|
|GET `/api/orders/{id}/contract-lookup`|anonymous/401|admin/200|—|—|
|POST `/api/orders/{id}/contract-submit`|anonymous/401|—|—|—|
|POST `/api/orders/{id}/contract-link`|anonymous/401|admin/200|admin/409|—|
|GET `/api/gifts`|anonymous/401|admin/200|customer/403|—|
|GET `/api/gifts/export`|anonymous/401|admin/200|—|—|
|GET `/api/reports/gifts`|anonymous/401|admin/200|customer/403|—|
|GET `/api/reports/gifts/export`|anonymous/401|admin/200|—|—|
|GET `/api/rebates`|anonymous/401|admin/200|customer/403|—|
|GET `/api/rebates/export`|anonymous/401|admin/200|—|—|
|GET `/api/month-end/export`|anonymous/401|admin/200|—|—|
