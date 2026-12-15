use super::*;
use crate::freight;

pub(super) const KIND: &str = "customer-policies";

const CUSTOMER_NAME: usize = 0;
const PRODUCT_NAME: usize = 1;
const SALE_UNIT: usize = 2;
const REBATE_AMOUNT: usize = 3;
const REBATE_PERCENT: usize = 4;
const BUY_QUANTITY: usize = 5;
const GIFT_QUANTITY: usize = 6;
const GIFT_UNIT: usize = 7;
const FREIGHT: usize = 8;
const CUSTOMER_CODE: usize = 9;
const PRODUCT_CODE: usize = 10;
const GIFT_NAME: usize = 11;
const GIFT_CODE: usize = 12;
const REBATE_TYPE: usize = 13;
const REBATE_SCOPE: usize = 14;
const CATEGORY: usize = 15;
const REBATE_ENABLED: usize = 16;
const GIFT_SCOPE: usize = 19;
const GIFT_ARRANGEMENT: usize = 20;
const GIFT_LABEL: usize = 21;
const GIFT_REPEAT: usize = 22;
const GIFT_MAX_USES: usize = 23;
const GIFT_ENABLED: usize = 24;

pub(in crate::policy_import) const COLUMNS: [&str; 27] = [
    "客户名称",
    "销售商品名称",
    "销售单位",
    "定额返利（元）",
    "返利比例（%）",
    "搭赠买入量",
    "搭赠赠送量",
    "赠品单位",
    "每单位运费（元）",
    "客户编号",
    "销售商品编号",
    "赠品商品名称",
    "赠品商品编号",
    "返利种类",
    "返利适用范围",
    "客户类别",
    "返利启用",
    "返利生效日",
    "返利截止日",
    "搭赠适用范围",
    "自动搭赠安排",
    "搭赠规则名称",
    "赠送方式",
    "单订单最多触发次数",
    "搭赠启用",
    "搭赠生效日",
    "搭赠截止日",
];
const REBATE_FIELDS: &[usize] = &[
    REBATE_AMOUNT,
    REBATE_PERCENT,
    REBATE_TYPE,
    REBATE_SCOPE,
    CATEGORY,
    REBATE_ENABLED,
    REBATE_ENABLED + 1,
    REBATE_ENABLED + 2,
];
const TIER_FIELDS: &[usize] = &[
    BUY_QUANTITY,
    GIFT_QUANTITY,
    GIFT_UNIT,
    GIFT_NAME,
    GIFT_CODE,
    GIFT_LABEL,
    GIFT_REPEAT,
    GIFT_MAX_USES,
];
const GIFT_FIELDS: &[usize] = &[
    GIFT_SCOPE,
    GIFT_ARRANGEMENT,
    GIFT_ENABLED,
    GIFT_ENABLED + 1,
    GIFT_ENABLED + 2,
];
const ALL_UNITS: &str = "全部单位";
const DEFAULT_UNIT: &str = "默认单位";

pub(super) fn template_csv() -> String {
    let mut csv = format!("\u{feff}{}\r\n", COLUMNS.join(","));
    for example in [
        [
            "模拟甲",
            "模拟点心",
            "包",
            "1.25",
            "",
            "10",
            "1",
            "包",
            "0.50",
        ],
        [
            "模拟甲",
            "模拟点心",
            "件",
            "",
            "2.5",
            "10",
            "2",
            "件",
            "1.50",
        ],
        ["模拟乙", "模拟点心", "包", "", "", "", "", "", "0"],
    ] {
        csv.push_str(&example.join(","));
        csv.push_str(&",".repeat(COLUMNS.len() - example.len()));
        csv.push_str("\r\n");
    }
    csv
}

fn filled(row: &CsvRow, column: usize) -> bool {
    !row.text(column).is_empty()
}

pub(super) fn needs_directory(rows: &[CsvRow]) -> bool {
    rows.iter().any(|row| {
        [
            CUSTOMER_NAME,
            CUSTOMER_CODE,
            PRODUCT_NAME,
            PRODUCT_CODE,
            GIFT_NAME,
            GIFT_CODE,
        ]
        .into_iter()
        .any(|column| filled(row, column))
    })
}

#[derive(Clone, Copy, Serialize)]
struct MatchedUnit<'a> {
    id: Option<i64>,
    name: &'a str,
}

#[derive(Default, Serialize)]
pub(super) struct RowUnits<'a> {
    sale_unit: Option<MatchedUnit<'a>>,
    gift_unit: Option<MatchedUnit<'a>>,
}

fn match_unit<'a>(
    validation: &mut RowValidation<'_>,
    column: usize,
    product: Option<&'a crate::directory::ProductChoice>,
    special: &'static str,
) -> Option<MatchedUnit<'a>> {
    let name = validation.source.text(column);
    if name.is_empty() {
        validation.issue(Some(column), "unit_required", "请填写对应商品的单位名称");
        return None;
    }
    let product = product?;
    let units = if column == GIFT_UNIT {
        let Some(units) = product.gift_units.as_ref() else {
            validation.issue(
                Some(column),
                "unit_not_found",
                "赠品单位档案无效，请先修正商品的单位档案",
            );
            return None;
        };
        units
    } else {
        &product.units
    };
    if name == special {
        return Some(MatchedUnit {
            id: None,
            name: special,
        });
    }
    let mut candidates = units.iter().filter(|(_, unit)| unit.trim() == name);
    match (candidates.next(), candidates.next()) {
        (Some((&id, name)), None) => Some(MatchedUnit { id: Some(id), name }),
        (None, _) => {
            let message = if column == GIFT_UNIT {
                "该商品档案没有可固定指定的同名赠品单位。如需随商品默认单位，请填写「默认单位」"
            } else {
                "该商品档案没有此单位，请核对单位名称与档案"
            };
            validation.issue(Some(column), "unit_not_found", message);
            None
        }
        _ => {
            validation.issue(
                Some(column),
                "unit_ambiguous",
                "该商品档案有多个同名单位，请先核对商品单位档案",
            );
            None
        }
    }
}

#[derive(Default)]
struct WindowPatch {
    enabled: Option<bool>,
    starts_on: Option<Option<NaiveDate>>,
    ends_on: Option<Option<NaiveDate>>,
}

impl WindowPatch {
    fn parse(validation: &mut RowValidation<'_>, column: usize) -> Self {
        let row = validation.source;
        let date = |validation: &mut RowValidation<'_>, index| match row.text(index) {
            "" => None,
            "不限" => Some(None),
            _ => validation.check(index, row.date(index, COLUMNS[index])),
        };
        Self {
            enabled: filled(row, column)
                .then(|| validation.check(column, row.boolean(column, COLUMNS[column], true)))
                .flatten(),
            starts_on: date(validation, column + 1),
            ends_on: date(validation, column + 2),
        }
    }

    fn apply(&self, current: Option<&RuleState>) -> std::result::Result<Window, OffsetIssue> {
        let bound = |patch, current: Option<&str>, offset| {
            if let Some(date) = patch {
                return Ok(date);
            }
            current
                .map(|text| {
                    NaiveDate::parse_from_str(text, "%Y-%m-%d").map_err(|_| OffsetIssue {
                        offset,
                        code: "date_protected",
                        message: "现有规则日期无效，请先到「优惠与规则」修正",
                    })
                })
                .transpose()
        };
        let starts_on = bound(
            self.starts_on,
            current.and_then(|state| state.starts_on.as_deref()),
            1,
        )?;
        let ends_on = bound(
            self.ends_on,
            current.and_then(|state| state.ends_on.as_deref()),
            2,
        )?;
        if matches!((starts_on, ends_on), (Some(start), Some(end)) if start > end) {
            return Err(OffsetIssue {
                offset: if self.ends_on.is_some() { 2 } else { 1 },
                code: "date_order",
                message: "生效日不能晚于截止日，请核对填写值和原有日期",
            });
        }
        Ok(Window {
            enabled: self
                .enabled
                .unwrap_or_else(|| current.is_none_or(|state| state.enabled)),
            starts_on,
            ends_on,
        })
    }
}

struct OffsetIssue {
    offset: usize,
    code: &'static str,
    message: &'static str,
}

#[derive(Clone, Copy, PartialEq)]
enum RebateScope {
    Product,
    Customer,
    Category,
}

impl RebateScope {
    fn name(self) -> &'static str {
        match self {
            Self::Product => "customer_product",
            Self::Customer => "customer_all",
            Self::Category => "category",
        }
    }
}

struct RebateDraft {
    rule: RebateSave,
    window: WindowPatch,
    value_column: usize,
}

async fn rebate_draft(
    conn: &mut SqliteConnection,
    validation: &mut RowValidation<'_>,
    scope: RebateScope,
    customer_id: Option<i64>,
    product_id: Option<i64>,
    unit_id: Option<i64>,
) -> Result<Option<RebateDraft>> {
    let row = validation.source;
    let category = if scope == RebateScope::Category {
        let name = row.text(CATEGORY);
        if !(1..=120).contains(&name.chars().count()) || name.chars().any(char::is_control) {
            validation.issue(
                Some(CATEGORY),
                "invalid_category",
                "客户类别须为 1 至 120 字且不含控制字符",
            );
        }
        Some(name.to_owned())
    } else {
        validation.blank(&[CATEGORY], "只有客户类别返利可以填写客户类别");
        None
    };
    let type_id = if filled(row, REBATE_TYPE) {
        match rebate_types::type_id(conn, row.text(REBATE_TYPE)).await {
            Ok(id) => Some(id),
            Err(error) if error.0.is_client_error() => {
                validation.issue(
                    Some(REBATE_TYPE),
                    "rebate_type_not_found",
                    "请填写「返利种类管理」中已有的名称",
                );
                None
            }
            Err(error) => return Err(error),
        }
    } else {
        Some(rebate_types::NORMAL)
    };
    let amount = filled(row, REBATE_AMOUNT);
    let percent = filled(row, REBATE_PERCENT);
    if amount && percent {
        validation.issue(
            Some(REBATE_PERCENT),
            "rebate_method_conflict",
            "定额返利和返利比例只能填写一项",
        );
    } else if !amount && !percent {
        validation.issue(
            Some(REBATE_AMOUNT),
            "rebate_value_required",
            "请填写定额返利或返利比例",
        );
    }
    if scope != RebateScope::Product {
        let message = "客户类别和客户全部商品只支持正常返利的成交额比例";
        if amount {
            validation.issue(Some(REBATE_AMOUNT), "scope_rebate_method", message);
        }
        if type_id.is_some_and(|id| id != rebate_types::NORMAL) {
            validation.issue(Some(REBATE_TYPE), "scope_rebate_type", message);
        }
    }
    let per_unit_cents = amount
        .then(|| {
            validation.check(
                REBATE_AMOUNT,
                row.amount(REBATE_AMOUNT, COLUMNS[REBATE_AMOUNT], 1_000_000),
            )
        })
        .flatten();
    let rate_bps = percent
        .then(|| {
            validation.check(
                REBATE_PERCENT,
                row.amount(REBATE_PERCENT, COLUMNS[REBATE_PERCENT], 10_000),
            )
        })
        .flatten();
    let window = WindowPatch::parse(validation, REBATE_ENABLED);
    Ok(type_id.map(|type_id| RebateDraft {
        rule: RebateSave {
            scope: scope.name().to_owned(),
            category,
            customer_id: if scope == RebateScope::Category {
                None
            } else {
                customer_id
            },
            product_id: product_id.filter(|_| scope == RebateScope::Product),
            unit_id: unit_id.filter(|_| scope == RebateScope::Product),
            type_id,
            rate_bps: rate_bps.unwrap_or_default(),
            per_unit_cents,
            enabled: true,
            starts_on: None,
            ends_on: None,
        },
        window,
        value_column: if amount {
            REBATE_AMOUNT
        } else {
            REBATE_PERCENT
        },
    }))
}

struct TierDraft {
    buy_quantity: i64,
    buy_unit_id: Option<i64>,
    gift_product_id: i64,
    gift_quantity: i64,
    gift_unit: Option<Option<i64>>,
    label: Option<String>,
    repeat: Option<bool>,
    max_uses: Option<Option<i64>>,
}

type TierKey = (Option<i64>, i64);

impl TierDraft {
    fn key(&self) -> TierKey {
        (self.buy_unit_id, self.buy_quantity)
    }

    fn apply(
        self,
        current: Option<&Tier>,
        line: u64,
        directory: &DirectoryView<'_>,
        issues: &mut Vec<Issue>,
    ) -> Option<Tier> {
        if current.is_some_and(rebate_gift_rules::tier_has_split) {
            issues.push(issue(
                line,
                BUY_QUANTITY,
                "split_protected",
                "该档位已有拆分搭赠，请到「优惠与规则」修改此档位",
            ));
            return None;
        }
        let gift_unit_id = match self.gift_unit {
            Some(unit_id) => unit_id,
            None if current.is_some_and(|tier| tier.gift_product_id == self.gift_product_id) => {
                current.and_then(|tier| tier.gift_unit_id)
            }
            None => {
                issues.push(issue(
                    line,
                    GIFT_UNIT,
                    "unit_required",
                    "新增档位或更换赠品时，请填写赠品单位名称或「默认单位」",
                ));
                return None;
            }
        };
        let Some(available) = directory
            .products
            .get(&self.gift_product_id)
            .and_then(|product| product.gift_units.as_ref())
        else {
            issues.push(issue(
                line,
                GIFT_UNIT,
                "unit_not_found",
                "赠品单位档案无效，请先修正商品的单位档案",
            ));
            return None;
        };
        if gift_unit_id.is_some_and(|id| !available.contains_key(&id)) {
            issues.push(issue(
                line,
                GIFT_UNIT,
                "unit_not_found",
                "档案已无法使用原赠品单位，请先核对档案。如需随商品默认单位，请填写「默认单位」",
            ));
            return None;
        }
        let repeat = self
            .repeat
            .unwrap_or_else(|| current.is_some_and(|tier| tier.repeat));
        let max_uses = self
            .max_uses
            .unwrap_or_else(|| current.and_then(|tier| tier.max_uses));
        if !repeat && max_uses.is_some() {
            issues.push(issue(
                line,
                GIFT_MAX_USES,
                "tier_limit_requires_repeat",
                "只有循环赠送可以设置触发次数上限，切换为达标赠时请填写「不限」清除上限",
            ));
            return None;
        }
        Some(Tier {
            buy_quantity: self.buy_quantity,
            gift_product_id: self.gift_product_id,
            gift_quantity: self.gift_quantity,
            label: self
                .label
                .or_else(|| current.map(|tier| tier.label.clone()))
                .unwrap_or_else(|| "搭赠".to_owned()),
            repeat,
            max_uses,
            buy_unit_id: self.buy_unit_id,
            gift_unit_id,
            split: None,
        })
    }
}

fn tier_draft<'a>(
    validation: &mut RowValidation<'_>,
    directory: &DirectoryView<'a>,
    original: &mut OriginalRow<'a>,
    units: &mut RowUnits<'a>,
    product_id: Option<i64>,
) -> Option<TierDraft> {
    let row = validation.source;
    let gift_product_id = if filled(row, GIFT_CODE) || filled(row, GIFT_NAME) {
        validation.product_fields(GIFT_CODE, GIFT_NAME, &directory.index)
    } else {
        product_id
    };
    original.gift_product = directory.product(gift_product_id);
    if filled(row, GIFT_UNIT) {
        units.gift_unit = match_unit(
            validation,
            GIFT_UNIT,
            gift_product_id.and_then(|id| directory.products.get(&id).copied()),
            DEFAULT_UNIT,
        );
    }
    let buy_quantity = validation.check(
        BUY_QUANTITY,
        row.quantity(BUY_QUANTITY, COLUMNS[BUY_QUANTITY]),
    );
    let gift_quantity = validation.check(
        GIFT_QUANTITY,
        row.quantity(GIFT_QUANTITY, COLUMNS[GIFT_QUANTITY]),
    );
    let label = filled(row, GIFT_LABEL).then(|| row.text(GIFT_LABEL).to_owned());
    if label
        .as_ref()
        .is_some_and(|label| label.chars().count() > 120 || label.chars().any(char::is_control))
    {
        validation.issue(
            Some(GIFT_LABEL),
            "invalid_label",
            "搭赠规则名称最多 120 字且不含控制字符",
        );
    }
    let repeat = if filled(row, GIFT_REPEAT) {
        validation.choice(
            GIFT_REPEAT,
            &[("每满门槛赠一次", true), ("达标只赠一次", false)],
        )
    } else {
        None
    };
    let max_uses = match row.text(GIFT_MAX_USES) {
        "" => None,
        "不限" => Some(None),
        _ => validation
            .check(
                GIFT_MAX_USES,
                row.quantity(GIFT_MAX_USES, COLUMNS[GIFT_MAX_USES]),
            )
            .map(Some),
    };
    Some(TierDraft {
        buy_quantity: buy_quantity?,
        buy_unit_id: units.sale_unit?.id,
        gift_product_id: gift_product_id?,
        gift_quantity: gift_quantity?,
        gift_unit: units.gift_unit.map(|unit| unit.id),
        label,
        repeat,
        max_uses,
    })
}

struct GiftDraft {
    line: u64,
    no_auto_gift: bool,
    window: WindowPatch,
    tier: Option<TierDraft>,
}

#[derive(Serialize)]
pub(super) struct FreightSave {
    pub(super) customer_id: i64,
    pub(super) product_id: i64,
    pub(super) unit_id: i64,
    pub(super) unit_cents: i64,
    previous_revision: Option<i64>,
}

#[derive(Serialize)]
pub(super) struct CurrentFreight {
    pub(super) unit_cents: Option<i64>,
    pub(super) revision: Option<i64>,
}

impl FreightSave {
    pub(super) async fn write(
        &self,
        conn: &mut SqliteConnection,
        actor: &str,
        batch_id: &str,
    ) -> Result<i64> {
        freight::upsert_unit_cents(
            conn,
            self.customer_id,
            self.product_id,
            self.unit_id,
            self.unit_cents,
        )
        .await?;
        Ok(sqlx::query_scalar(
            "UPDATE customer_product_freight_audit SET actor=?, batch_id=?
             WHERE id=(SELECT MAX(id) FROM customer_product_freight_audit WHERE customer_id=? AND product_id=? AND unit_id=?)
                   AND id > ? RETURNING id",
        )
        .bind(actor)
        .bind(batch_id)
        .bind(self.customer_id)
        .bind(self.product_id)
        .bind(self.unit_id)
        .bind(self.previous_revision.unwrap_or_default())
        .fetch_one(conn)
        .await?)
    }
}

fn issue(line: u64, column: usize, code: &str, message: &str) -> Issue {
    Issue {
        line: Some(line),
        field: Some(COLUMNS[column].to_owned()),
        code: code.to_owned(),
        message: message.to_owned(),
    }
}

type ProductCoordinate = (Option<i64>, i64);
type RebateCoordinate = (
    String,
    Option<String>,
    Option<i64>,
    Option<i64>,
    i64,
    Option<i64>,
);

#[derive(Default)]
struct Drafts {
    rebates: BTreeMap<RebateCoordinate, (u64, RebateDraft)>,
    gifts: BTreeMap<ProductCoordinate, Vec<GiftDraft>>,
    freights: BTreeMap<(i64, i64, i64), (Vec<u64>, i64)>,
}

impl Drafts {
    async fn add_row<'a>(
        &mut self,
        conn: &mut SqliteConnection,
        directory: &DirectoryView<'a>,
        row: &'a CsvRow,
        plan: &mut Plan<'a>,
    ) -> Result<()> {
        let line = row.line();
        let mut validation = RowValidation::new(row, &COLUMNS);
        let mut original = validation.original();
        let mut units = RowUnits::default();
        let has_rebate = REBATE_FIELDS.iter().any(|&column| filled(row, column));
        let has_gift = GIFT_FIELDS
            .iter()
            .chain(TIER_FIELDS)
            .any(|&column| filled(row, column));
        let has_freight = filled(row, FREIGHT);
        if !has_rebate && !has_gift && !has_freight {
            validation.issue(
                Some(REBATE_AMOUNT),
                "policy_required",
                "每行须填写至少一项返利、搭赠或运费",
            );
        }
        let rebate_scope = if has_rebate {
            validation.choice_or(
                REBATE_SCOPE,
                RebateScope::Product,
                &[
                    ("客户指定商品", RebateScope::Product),
                    ("客户全部商品", RebateScope::Customer),
                    ("客户类别", RebateScope::Category),
                ],
            )
        } else {
            None
        };
        let gift_for_customer = if has_gift {
            validation.choice_or(GIFT_SCOPE, true, &[("指定客户", true), ("所有客户", false)])
        } else {
            None
        };
        let no_auto_gift = if has_gift {
            validation.choice_or(
                GIFT_ARRANGEMENT,
                false,
                &[("按本页档位赠送", false), ("不自动搭赠", true)],
            )
        } else {
            None
        };
        let need_customer = has_freight
            || gift_for_customer == Some(true)
            || matches!(
                rebate_scope,
                Some(RebateScope::Product | RebateScope::Customer)
            );
        let need_product = has_freight || has_gift || rebate_scope == Some(RebateScope::Product);
        let need_sale_unit = has_freight
            || no_auto_gift == Some(false)
            || rebate_scope == Some(RebateScope::Product);
        let customer_id = if need_customer {
            validation.customer_fields(CUSTOMER_CODE, CUSTOMER_NAME, &directory.index)
        } else {
            validation.blank(
                &[CUSTOMER_NAME, CUSTOMER_CODE],
                "本行政策无需指定客户，请将客户名称及编号留空",
            );
            None
        };
        let product_id = if need_product {
            validation.product_fields(PRODUCT_CODE, PRODUCT_NAME, &directory.index)
        } else {
            validation.blank(
                &[PRODUCT_NAME, PRODUCT_CODE],
                "本行政策无需指定商品，请将商品名称及编号留空",
            );
            None
        };
        original.customer = directory.customer(customer_id);
        original.product = directory.product(product_id);
        if need_sale_unit {
            units.sale_unit = match_unit(
                &mut validation,
                SALE_UNIT,
                product_id.and_then(|id| directory.products.get(&id).copied()),
                ALL_UNITS,
            );
        } else {
            validation.blank(
                &[SALE_UNIT],
                "本行政策适用于整组或不涉及商品，请将销售单位留空",
            );
        }
        let rebate = match rebate_scope {
            Some(scope) => {
                rebate_draft(
                    conn,
                    &mut validation,
                    scope,
                    customer_id,
                    product_id,
                    units.sale_unit.and_then(|unit| unit.id),
                )
                .await?
            }
            None => None,
        };
        let gift = match (gift_for_customer, no_auto_gift) {
            (Some(for_customer), Some(no_auto_gift)) => {
                let window = WindowPatch::parse(&mut validation, GIFT_ENABLED);
                let tier = if no_auto_gift {
                    validation.blank(TIER_FIELDS, "「不自动搭赠」作用于整组，请留空档位列");
                    None
                } else {
                    tier_draft(
                        &mut validation,
                        directory,
                        &mut original,
                        &mut units,
                        product_id,
                    )
                };
                product_id.map(|product_id| {
                    (
                        (customer_id.filter(|_| for_customer), product_id),
                        GiftDraft {
                            line,
                            no_auto_gift,
                            window,
                            tier,
                        },
                    )
                })
            }
            _ => None,
        };
        let freight = if has_freight {
            let cents = validation.check(FREIGHT, row.amount(FREIGHT, COLUMNS[FREIGHT], 1_000_000));
            let unit_id = units
                .sale_unit
                .and_then(|unit| unit.id)
                .filter(|id| *id > 0);
            if units.sale_unit.is_some() && unit_id.is_none() {
                validation.issue(
                    Some(SALE_UNIT),
                    "unit_required",
                    "运费须指定具体销售单位，不能使用全部单位",
                );
            }
            customer_id
                .zip(product_id)
                .zip(unit_id)
                .map(|((customer, product), unit)| (customer, product, unit))
                .zip(cents)
        } else {
            None
        };
        original.units = Some(units);
        plan.rows.push(original);
        if !validation.issues.is_empty() {
            plan.issues.extend(validation.issues);
            return Ok(());
        }
        if let Some(draft) = rebate {
            let rule = &draft.rule;
            let key = (
                rule.scope.clone(),
                rule.category.clone(),
                rule.customer_id,
                rule.product_id,
                rule.type_id,
                rule.unit_id,
            );
            match self.rebates.entry(key) {
                Entry::Vacant(entry) => {
                    entry.insert((line, draft));
                }
                Entry::Occupied(entry) => {
                    plan.issues.push(issue(
                        line,
                        draft.value_column,
                        "duplicate_rebate",
                        &format!("同一返利坐标已在第 {} 行填写", entry.get().0),
                    ));
                }
            }
        }
        if let Some((coordinate, draft)) = gift {
            self.gifts.entry(coordinate).or_default().push(draft);
        }
        if let Some((coordinate, cents)) = freight {
            let (lines, first_cents) = self
                .freights
                .entry(coordinate)
                .or_insert_with(|| (Vec::new(), cents));
            if *first_cents == cents {
                lines.push(line);
            } else {
                plan.issues.push(issue(
                    line,
                    FREIGHT,
                    "freight_conflict",
                    &format!("同一客户、商品和销售单位的运费与第 {} 行不一致", lines[0]),
                ));
            }
        }
        Ok(())
    }
}

#[derive(Default)]
struct GroupWindow {
    enabled: Option<(u64, bool)>,
    starts_on: Option<(u64, Option<NaiveDate>)>,
    ends_on: Option<(u64, Option<NaiveDate>)>,
}

impl GroupWindow {
    fn add(&mut self, draft: &GiftDraft, issues: &mut Vec<Issue>) {
        let line = draft.line;
        agree(
            &mut self.enabled,
            draft.window.enabled,
            line,
            GIFT_ENABLED,
            issues,
        );
        agree(
            &mut self.starts_on,
            draft.window.starts_on,
            line,
            GIFT_ENABLED + 1,
            issues,
        );
        agree(
            &mut self.ends_on,
            draft.window.ends_on,
            line,
            GIFT_ENABLED + 2,
            issues,
        );
    }

    fn patch(&self) -> WindowPatch {
        WindowPatch {
            enabled: self.enabled.map(|(_, value)| value),
            starts_on: self.starts_on.map(|(_, value)| value),
            ends_on: self.ends_on.map(|(_, value)| value),
        }
    }

    fn line(&self, offset: usize, fallback: u64) -> u64 {
        match offset {
            0 => self.enabled.map(|(line, _)| line),
            1 => self.starts_on.map(|(line, _)| line),
            _ => self.ends_on.map(|(line, _)| line),
        }
        .unwrap_or(fallback)
    }
}

fn agree<T: Copy + PartialEq>(
    first: &mut Option<(u64, T)>,
    value: Option<T>,
    line: u64,
    column: usize,
    issues: &mut Vec<Issue>,
) {
    let Some(value) = value else { return };
    let (first_line, first_value) = *first.get_or_insert((line, value));
    if first_value != value {
        issues.push(issue(
            line,
            column,
            "gift_group_mismatch",
            &format!("启用状态及日期对同一搭赠组生效，此值与第 {first_line} 行不一致"),
        ));
    }
}

struct GiftGroup {
    lines: Vec<u64>,
    changes: BTreeMap<TierKey, (u64, TierDraft)>,
    window: GroupWindow,
    no_auto_gift: bool,
}

impl GiftGroup {
    fn new(drafts: Vec<GiftDraft>, issues: &mut Vec<Issue>) -> Self {
        let first = &drafts[0];
        let first_line = first.line;
        let mut group = Self {
            lines: Vec::with_capacity(drafts.len()),
            changes: BTreeMap::new(),
            window: GroupWindow::default(),
            no_auto_gift: first.no_auto_gift,
        };
        for draft in drafts {
            group.lines.push(draft.line);
            group.window.add(&draft, issues);
            if draft.no_auto_gift != group.no_auto_gift {
                issues.push(issue(
                    draft.line,
                    GIFT_ARRANGEMENT,
                    "gift_group_mismatch",
                    &format!("同一搭赠组不能同时设置档位与不自动搭赠，请核对第 {first_line} 行"),
                ));
            } else if draft.no_auto_gift && draft.line != first_line {
                issues.push(issue(
                    draft.line,
                    GIFT_ARRANGEMENT,
                    "duplicate_no_auto_gift",
                    &format!("同一搭赠组只能填写一次不自动搭赠，请核对第 {first_line} 行"),
                ));
            }
            if let Some(tier) = draft.tier {
                match group.changes.entry(tier.key()) {
                    Entry::Vacant(entry) => {
                        entry.insert((draft.line, tier));
                    }
                    Entry::Occupied(entry) => {
                        issues.push(issue(
                            draft.line,
                            BUY_QUANTITY,
                            "duplicate_tier",
                            &format!("同一单位和门槛已在第 {} 行填写", entry.get().0),
                        ));
                    }
                }
            }
        }
        group
    }

    fn apply(
        self,
        coordinate: ProductCoordinate,
        current: Option<&CurrentGift>,
        directory: &DirectoryView<'_>,
        issues: &mut Vec<Issue>,
    ) -> Result<Option<(Vec<u64>, GiftSave)>> {
        let first_line = self.lines[0];
        let (customer_id, product_id) = coordinate;
        if current.is_some_and(|rule| rule.no_auto_gift)
            && !self.no_auto_gift
            && self.changes.keys().all(|(unit_id, _)| unit_id.is_some())
        {
            issues.push(issue(
                first_line,
                GIFT_ARRANGEMENT,
                "gift_group_protected",
                "该规则已按全部单位阻断搭赠，取消阻断会影响其他单位，请到「优惠与规则」调整",
            ));
            return Ok(None);
        }
        let window = match self.window.patch().apply(current.map(|rule| &rule.state)) {
            Ok(window) => window,
            Err(error) => {
                issues.push(issue(
                    self.window.line(error.offset, first_line),
                    GIFT_ENABLED + error.offset,
                    error.code,
                    error.message,
                ));
                return Ok(None);
            }
        };
        let old_tiers = current
            .map(CurrentGift::tiers)
            .transpose()?
            .unwrap_or_default();
        let old_count = old_tiers.len();
        let mut tiers: BTreeMap<_, _> = old_tiers
            .into_iter()
            .map(|tier| ((tier.buy_unit_id, tier.buy_quantity), tier))
            .collect();
        if tiers.len() != old_count {
            issues.push(issue(
                first_line,
                BUY_QUANTITY,
                "gift_group_protected",
                "现有搭赠规则包含重复档位，请先到「优惠与规则」修正",
            ));
            return Ok(None);
        }
        let before = issues.len();
        if tiers.keys().any(|key| !self.changes.contains_key(key)) {
            if self.no_auto_gift {
                issues.push(issue(
                    first_line,
                    GIFT_ARRANGEMENT,
                    "gift_group_protected",
                    "已有档位会受影响，请到「优惠与规则」修改整组搭赠安排",
                ));
            }
            if let Some(current) = current {
                let projected = RuleState::new(window.enabled, window.starts_on, window.ends_on);
                for (offset, changed) in [
                    (0, projected.enabled != current.state.enabled),
                    (1, projected.starts_on != current.state.starts_on),
                    (2, projected.ends_on != current.state.ends_on),
                ] {
                    if changed {
                        issues.push(issue(self.window.line(offset, first_line), GIFT_ENABLED + offset, "gift_group_protected",
                            "修改启用状态或有效期会影响本批未涉及的档位，请到「优惠与规则」修改整组"));
                    }
                }
            }
        }
        for (key, (line, draft)) in self.changes {
            if let Some(tier) = draft.apply(tiers.get(&key), line, directory, issues) {
                tiers.insert(key, tier);
            }
        }
        if issues.len() != before {
            return Ok(None);
        }
        let mut rule = GiftSave {
            scope: if customer_id.is_some() {
                "customer"
            } else {
                "all"
            }
            .to_owned(),
            customer_id,
            product_id,
            no_auto_gift: self.no_auto_gift,
            enabled: window.enabled,
            starts_on: window.starts_on,
            ends_on: window.ends_on,
            tiers: tiers.into_values().collect(),
        };
        let original_tiers = rule.tiers.clone();
        if let Err(error) = checked_gift(&mut rule) {
            issues.push(issue(
                first_line,
                BUY_QUANTITY,
                "invalid_rule",
                &error.1.message,
            ));
            return Ok(None);
        }
        if rule.tiers != original_tiers {
            issues.push(issue(
                first_line,
                BUY_QUANTITY,
                "gift_group_protected",
                "现有档位需要调整后才能保存，请先到「优惠与规则」修正",
            ));
            return Ok(None);
        }
        Ok(Some((self.lines, rule)))
    }
}

impl<'a> Plan<'a> {
    fn record_unified_change(
        &mut self,
        impact: Impact<'a>,
        rule: Rule,
        revision: serde_json::Value,
        overwrite: bool,
        column: usize,
    ) {
        if impact.action == Action::Overwrite && !overwrite {
            self.issues.extend(impact.lines.iter().map(|&line| {
                issue(
                    line,
                    column,
                    "overwrite_required",
                    "已有规则会改变，请检查新旧值并允许覆盖后重新预检",
                )
            }));
        }
        self.record_change(impact, rule, revision);
    }
}

pub(super) async fn build_plan<'a>(
    conn: &mut SqliteConnection,
    rows: &'a [CsvRow],
    snapshot: Option<&'a Snapshot>,
    overwrite: bool,
) -> Result<Plan<'a>> {
    let directory = DirectoryView::new(snapshot);
    let mut plan = Plan {
        row_count: rows.len(),
        ..Plan::default()
    };
    let mut drafts = Drafts::default();
    for row in rows {
        drafts.add_row(conn, &directory, row, &mut plan).await?;
    }
    for (line, draft) in drafts.rebates.into_values() {
        let RebateDraft {
            mut rule,
            window,
            value_column,
        } = draft;
        let current = current_rebate(conn, &rule).await?;
        let window = match window.apply(current.as_ref().map(|rule| &rule.state)) {
            Ok(window) => window,
            Err(error) => {
                plan.issues.push(issue(
                    line,
                    REBATE_ENABLED + error.offset,
                    error.code,
                    error.message,
                ));
                continue;
            }
        };
        rule.enabled = window.enabled;
        rule.starts_on = window.starts_on;
        rule.ends_on = window.ends_on;
        if let Err(error) = checked_rebate(&rule) {
            plan.issues
                .push(issue(line, value_column, "invalid_rule", &error.1.message));
            continue;
        }
        let rule = Rule::Rebate(rule);
        let (impact, revision) = describe_change(
            conn,
            &rule,
            vec![line],
            &directory,
            CurrentRule::Rebate(current),
            true,
        )
        .await?;
        plan.record_unified_change(impact, rule, revision, overwrite, value_column);
    }
    for (coordinate, drafts) in drafts.gifts {
        let before = plan.issues.len();
        let group = GiftGroup::new(drafts, &mut plan.issues);
        if plan.issues.len() != before {
            continue;
        }
        let (customer_id, product_id) = coordinate;
        let scope = if customer_id.is_some() {
            "customer"
        } else {
            "all"
        };
        let current = current_gift(conn, scope, customer_id, product_id).await?;
        if let Some((lines, rule)) =
            group.apply(coordinate, current.as_ref(), &directory, &mut plan.issues)?
        {
            let column = if rule.no_auto_gift {
                GIFT_ARRANGEMENT
            } else {
                BUY_QUANTITY
            };
            let rule = Rule::Gift(rule);
            let (impact, revision) = describe_change(
                conn,
                &rule,
                lines,
                &directory,
                CurrentRule::Gift(current),
                true,
            )
            .await?;
            plan.record_unified_change(impact, rule, revision, overwrite, column);
        }
    }
    for ((customer_id, product_id, unit_id), (lines, unit_cents)) in drafts.freights {
        let current = CurrentFreight {
            unit_cents: sqlx::query_scalar("SELECT unit_cents FROM customer_product_freight WHERE customer_id=? AND product_id=? AND unit_id=?")
                .bind(customer_id).bind(product_id).bind(unit_id).fetch_optional(&mut *conn).await?,
            revision: freight::latest_revision(conn,customer_id,product_id,unit_id).await?,
        };
        let rule = Rule::Freight(FreightSave {
            customer_id,
            product_id,
            unit_id,
            unit_cents,
            previous_revision: current.revision,
        });
        let (impact, revision) = describe_change(
            conn,
            &rule,
            lines,
            &directory,
            CurrentRule::Freight(current),
            true,
        )
        .await?;
        plan.record_unified_change(impact, rule, revision, overwrite, FREIGHT);
    }
    Ok(plan)
}
