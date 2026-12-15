use super::*;
use crate::rebate_gift_rules::{GiftSave, PolicyJson, RebateSave, checked_gift, checked_rebate};
use axum::{
    extract::FromRequestParts,
    http::{StatusCode, request::Parts},
    response::{IntoResponse, Response},
};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use ring::{
    digest::{SHA256, digest},
    hmac,
    rand::SystemRandom,
};
use serde_json::json;
use sqlx::FromRow;
use uuid::Uuid;

#[path = "policy_import_combined.rs"]
pub(super) mod combined;

const EXPECTED_ACCOUNT_HEADER: &str = "X-Policy-Expected-Account";

pub(crate) struct ImportAccount(Identity);

impl FromRequestParts<AppState> for ImportAccount {
    type Rejection = Response;

    async fn from_request_parts(
        parts: &mut Parts,
        state: &AppState,
    ) -> std::result::Result<Self, Response> {
        let identity = Identity::from_request_parts(parts, state)
            .await
            .map_err(IntoResponse::into_response)?;
        rules::require_admin(identity.clone()).map_err(IntoResponse::into_response)?;

        let headers = parts.headers.get_all(EXPECTED_ACCOUNT_HEADER);
        let mut values = headers.iter();
        let (code, error) = match (
            values.next().filter(|value| !value.is_empty()),
            values.next(),
        ) {
            (None, None) => (
                "import_account_required",
                "请刷新页面后重新打开导入，已有批次请用原账号查询。",
            ),
            (Some(value), None)
                if value.as_bytes()
                    == URL_SAFE_NO_PAD
                        .encode(identity.username.as_bytes())
                        .as_bytes() =>
            {
                return Ok(Self(identity));
            }
            _ => (
                "import_account_mismatch",
                "登录账号已变更，请在本标签页重新登录原账号后查询原批次。",
            ),
        };
        Err((
            StatusCode::CONFLICT,
            Json(json!({"code": code, "error": error})),
        )
            .into_response())
    }
}

static PREVIEW_KEY: std::sync::LazyLock<hmac::Key> = std::sync::LazyLock::new(|| {
    hmac::Key::generate(hmac::HMAC_SHA256, &SystemRandom::new())
        .expect("platform random number generator must be available")
});

#[derive(Serialize, Deserialize)]
struct Issue {
    line: Option<u64>,
    field: Option<String>,
    code: String,
    message: String,
}

impl From<CsvProblem> for Issue {
    fn from(problem: CsvProblem) -> Self {
        Self {
            line: problem.line,
            field: None,
            code: problem.code.to_owned(),
            message: problem.message.to_owned(),
        }
    }
}

#[derive(Serialize)]
struct Matched<'a> {
    id: i64,
    code: Option<&'a str>,
    name: &'a str,
}

#[derive(Serialize)]
struct OriginalRow<'a> {
    line: u64,
    fields: BTreeMap<&'static str, &'a str>,
    customer: Option<Matched<'a>>,
    product: Option<Matched<'a>>,
    gift_product: Option<Matched<'a>>,
    #[serde(flatten)]
    units: Option<combined::RowUnits<'a>>,
}

#[derive(Default, Serialize, Deserialize)]
struct Counts {
    count: usize,
    created: usize,
    overwritten: usize,
    unchanged: usize,
}

#[derive(Clone, Copy, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Action {
    Create,
    Overwrite,
    Unchanged,
}

#[derive(Serialize)]
struct Impact<'a> {
    #[serde(skip_serializing_if = "Option::is_none")]
    kind: Option<&'static str>,
    scope: String,
    category: Option<String>,
    customer_id: Option<i64>,
    product_id: Option<i64>,
    type_id: Option<i64>,
    unit_id: Option<i64>,
    lines: Vec<u64>,
    action: Action,
    rule_id: Option<i64>,
    version: Option<i64>,
    old_state: Option<serde_json::Value>,
    new_state: serde_json::Value,
    replaces_entire_group: bool,
    old_tiers: Vec<PreviewTier<'a>>,
    new_tiers: Vec<PreviewTier<'a>>,
}

#[derive(Serialize)]
struct PreviewTier<'a> {
    #[serde(flatten)]
    tier: Tier,
    gift_product: Option<Matched<'a>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    buy_unit_name: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    gift_unit_name: Option<&'a str>,
}

#[derive(Clone, FromRow, PartialEq, Serialize)]
struct RuleState {
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
}

impl RuleState {
    fn new(enabled: bool, starts_on: Option<NaiveDate>, ends_on: Option<NaiveDate>) -> Self {
        Self {
            enabled,
            starts_on: starts_on.map(|day| day.to_string()),
            ends_on: ends_on.map(|day| day.to_string()),
        }
    }
}

#[derive(Default, Serialize)]
struct Plan<'a> {
    issues: Vec<Issue>,
    row_count: usize,
    rows: Vec<OriginalRow<'a>>,
    #[serde(flatten)]
    counts: Counts,
    #[serde(rename = "impacts")]
    changes: Vec<Change<'a>>,
}

#[derive(Serialize)]
struct Change<'a> {
    #[serde(flatten)]
    impact: Impact<'a>,
    #[serde(skip)]
    rule: Rule,
    #[serde(skip)]
    revision: serde_json::Value,
}

#[derive(Serialize)]
enum Rule {
    Rebate(RebateSave),
    Gift(GiftSave),
    Freight(combined::FreightSave),
}

#[derive(Deserialize)]
pub(crate) struct PreviewInput {
    csv: String,
    #[serde(default)]
    overwrite: bool,
}

#[derive(Deserialize)]
pub(crate) struct ConfirmInput {
    csv: String,
    preview_token: String,
    batch_id: String,
    #[serde(default)]
    overwrite: bool,
}

#[derive(Serialize, Deserialize)]
struct Receipt {
    batch_id: String,
    kind: String,
    status: BatchStatus,
    code: ReceiptCode,
    message: String,
    issues: Vec<Issue>,
    #[serde(flatten)]
    counts: Counts,
}

#[derive(Serialize)]
pub(crate) struct ReceiptResponse {
    actor: String,
    #[serde(flatten)]
    receipt: Receipt,
}

impl ReceiptResponse {
    fn with_status(self) -> (StatusCode, Json<Self>) {
        (self.receipt.http_status(), Json(self))
    }
}

#[derive(Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
enum BatchStatus {
    Succeeded,
    Rejected,
}

#[derive(Deserialize, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum ReceiptCode {
    Committed,
    PreviewStale,
    BatchClosed,
}

impl Receipt {
    fn http_status(&self) -> StatusCode {
        match self.status {
            BatchStatus::Succeeded => StatusCode::OK,
            BatchStatus::Rejected => StatusCode::CONFLICT,
        }
    }
}

fn batch_columns(kind: &str) -> Result<&'static [&'static str]> {
    match kind {
        "rebate-rules" => Ok(&REBATE_RULES),
        "gift-rules" => Ok(&GIFT_RULES),
        combined::KIND => Ok(&combined::COLUMNS),
        _ => Err(Error::missing("未知的政策导入类型")),
    }
}

fn batch_needs_directory(kind: &str, rows: &[CsvRow]) -> bool {
    if kind == combined::KIND {
        combined::needs_directory(rows)
    } else {
        needs_directory(kind, rows)
    }
}

pub(crate) async fn template(identity: Identity) -> Result<Response> {
    rules::require_admin(identity)?;
    Ok((
        [
            (axum::http::header::CONTENT_TYPE, "text/csv; charset=utf-8"),
            (
                axum::http::header::CONTENT_DISPOSITION,
                "attachment; filename=\"customer-policies-import.csv\"",
            ),
            (axum::http::header::CACHE_CONTROL, "no-store"),
        ],
        combined::template_csv(),
    )
        .into_response())
}

fn read_file(csv: &str, columns: &[&str]) -> (Vec<CsvRow>, Vec<Issue>) {
    let mut issues = Vec::new();
    let rows = read_csv(csv, columns, true, |problem| {
        issues.push(problem.into());
        Ok(())
    })
    .unwrap_or_else(|problem| {
        issues.push(problem.into());
        Vec::new()
    });
    (rows, issues)
}

fn hex_digest(bytes: &[u8]) -> String {
    hex(digest(&SHA256, bytes).as_ref())
}

pub(crate) fn sign_preview(payload: &[u8]) -> String {
    hex(hmac::sign(&PREVIEW_KEY, payload).as_ref())
}

pub(crate) fn verify_preview(payload: &[u8], token: &str) -> Result<()> {
    hmac::verify(&PREVIEW_KEY, payload, &parse_token(token)?)
        .map_err(|_| Error::conflict("预检后数据已发生变化，请重新预检"))
}

fn hex(bytes: &[u8]) -> String {
    use std::fmt::Write;
    let mut output = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        write!(output, "{byte:02x}").expect("writing to String cannot fail");
    }
    output
}

fn preview_payload(
    plan: &Plan<'_>,
    change_context: &ChangeContext<'_>,
    snapshot: Option<&Snapshot>,
) -> Result<Option<Vec<u8>>> {
    if !plan.issues.is_empty() {
        return Ok(None);
    }
    let product_ids: HashSet<_> = plan
        .rows
        .iter()
        .flat_map(|row| [row.product.as_ref(), row.gift_product.as_ref()])
        .flatten()
        .map(|matched| matched.id)
        .collect();
    let units: BTreeMap<_, _> = snapshot
        .into_iter()
        .flat_map(|snapshot| &snapshot.products)
        .filter(|product| product_ids.contains(&product.id))
        .map(|product| (product.id, &product.unit))
        .collect();
    let revisions: Vec<_> = plan
        .changes
        .iter()
        .map(|change| (&change.impact, &change.rule, &change.revision))
        .collect();
    let payload = (
        "policy-import-v1",
        change_context.actor,
        change_context.kind,
        change_context.file_digest,
        snapshot.and(change_context.directory_source.as_deref()),
        &plan.rows,
        revisions,
        units,
    );
    let content = if change_context.kind == combined::KIND {
        let matched_units: BTreeMap<_, _> = snapshot
            .into_iter()
            .flat_map(|snapshot| &snapshot.products)
            .filter(|product| product_ids.contains(&product.id))
            .map(|product| {
                (
                    product.id,
                    (product.default_unit_id, &product.units, &product.gift_units),
                )
            })
            .collect();
        serde_json::to_vec(&(payload, change_context.overwrite, matched_units))?
    } else {
        serde_json::to_vec(&payload)?
    };
    Ok(Some(content))
}

struct ChangeContext<'a> {
    actor: &'a str,
    kind: &'a str,
    file_digest: &'a str,
    directory_source: Option<String>,
    overwrite: bool,
}

pub(crate) async fn preview(
    ImportAccount(identity): ImportAccount,
    State(state): State<AppState>,
    Path(kind): Path<String>,
    PolicyJson(input): PolicyJson<PreviewInput>,
) -> Result<Json<serde_json::Value>> {
    let columns = batch_columns(&kind)?;
    let (rows, issues) = read_file(&input.csv, columns);
    let directory_source = state.catalog.zhibang_url();
    let snapshot = if batch_needs_directory(&kind, &rows) {
        Some(state.catalog.directory_for_import().await?)
    } else {
        None
    };
    let mut transaction = state.db.begin().await?;
    let mut plan = build_plan(
        &mut transaction,
        &kind,
        &rows,
        snapshot.as_deref(),
        input.overwrite,
    )
    .await?;
    transaction.commit().await?;
    plan.issues.extend(issues);
    plan.sort_issues();
    let context = ChangeContext {
        actor: &identity.username,
        kind: &kind,
        file_digest: &hex_digest(input.csv.as_bytes()),
        directory_source,
        overwrite: input.overwrite,
    };
    let mut body = serde_json::to_value(&plan)?;
    let token = preview_payload(&plan, &context, snapshot.as_deref())?
        .map(|payload| sign_preview(&payload));
    body["preview_token"] = json!(token);
    body["actor"] = json!(identity.username);
    body["kind"] = json!(kind);
    Ok(Json(body))
}

fn batch_id(raw: &str) -> Result<String> {
    Uuid::parse_str(raw)
        .ok()
        .filter(|id| {
            id.get_version() == Some(uuid::Version::Random)
                && id.get_variant() == uuid::Variant::RFC4122
        })
        .map(|id| id.to_string())
        .ok_or_else(|| Error::bad("批次号须为 UUID v4"))
}

async fn receipt(
    conn: &mut SqliteConnection,
    actor: &str,
    batch_id: &str,
) -> Result<Option<(String, Receipt)>> {
    let stored: Option<(String, String)> = sqlx::query_as(
        "SELECT request_digest, receipt FROM policy_import_batches WHERE actor=? AND batch_id=?",
    )
    .bind(actor)
    .bind(batch_id)
    .fetch_optional(conn)
    .await?;
    stored
        .map(|(request_digest, body)| Ok((request_digest, serde_json::from_str(&body)?)))
        .transpose()
}

fn replay(
    stored: Option<(String, Receipt)>,
    kind: &str,
    request_digest: &str,
) -> Result<Option<Receipt>> {
    match stored {
        Some((digest, receipt))
            if receipt.kind == kind
                && (digest == request_digest || receipt.code == ReceiptCode::BatchClosed) =>
        {
            Ok(Some(receipt))
        }
        Some(_) => Err(batch_conflict()),
        None => Ok(None),
    }
}

fn batch_conflict() -> Error {
    Error::conflict("批次号已用于其他请求，请核对原批次结果")
}

pub(crate) async fn close_batch(
    ImportAccount(identity): ImportAccount,
    State(state): State<AppState>,
    Path((kind, raw_id)): Path<(String, String)>,
) -> Result<Json<ReceiptResponse>> {
    batch_columns(&kind)?;
    let id = batch_id(&raw_id)?;
    let mut transaction = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let result =
        if let Some((_, existing)) = receipt(&mut transaction, &identity.username, &id).await? {
            if existing.kind != kind {
                return Err(batch_conflict());
            }
            existing
        } else {
            let closed = Receipt {
                batch_id: id,
                kind,
                status: BatchStatus::Rejected,
                code: ReceiptCode::BatchClosed,
                message: "批次已结束，未导入任何规则".to_owned(),
                issues: Vec::new(),
                counts: Counts::default(),
            };
            store_receipt(&mut transaction, &identity.username, "", &closed).await?;
            closed
        };
    transaction.commit().await?;
    Ok(Json(ReceiptResponse {
        actor: identity.username,
        receipt: result,
    }))
}

pub(crate) async fn batch_status(
    ImportAccount(identity): ImportAccount,
    State(state): State<AppState>,
    Path((kind, raw_id)): Path<(String, String)>,
) -> Result<Response> {
    batch_columns(&kind)?;
    let id = batch_id(&raw_id)?;
    let stored = receipt(&mut *state.db.acquire().await?, &identity.username, &id).await?;
    match stored {
        Some((_, receipt)) if receipt.kind == kind => Ok(Json(ReceiptResponse {
            actor: identity.username,
            receipt,
        })
        .into_response()),
        Some(_) => Err(batch_conflict()),
        None => Ok((
            StatusCode::NOT_FOUND,
            Json(json!({
                "code": "batch_pending",
                "actor": identity.username,
                "kind": kind,
                "batch_id": id,
                "error": "该批次尚无最终结果",
            })),
        )
            .into_response()),
    }
}

pub(crate) async fn confirm(
    ImportAccount(identity): ImportAccount,
    State(state): State<AppState>,
    Path(kind): Path<String>,
    PolicyJson(input): PolicyJson<ConfirmInput>,
) -> Result<(StatusCode, Json<ReceiptResponse>)> {
    let columns = batch_columns(&kind)?;
    let id = batch_id(&input.batch_id)?;
    if input.csv.len() > MAX_CSV_BYTES {
        return Err(Error::bad("CSV 文件最大 512 KB"));
    }
    let token = parse_token(&input.preview_token)?;
    let context = ChangeContext {
        actor: &identity.username,
        kind: &kind,
        file_digest: &hex_digest(input.csv.as_bytes()),
        directory_source: state.catalog.zhibang_url(),
        overwrite: input.overwrite,
    };
    let request = (&kind, context.file_digest, &input.preview_token);
    let request_digest = hex_digest(&if kind == combined::KIND {
        serde_json::to_vec(&(request, input.overwrite))?
    } else {
        serde_json::to_vec(&request)?
    });
    let stored = receipt(&mut *state.db.acquire().await?, context.actor, &id).await?;
    if let Some(receipt) = replay(stored, &kind, &request_digest)? {
        return Ok(ReceiptResponse {
            actor: identity.username,
            receipt,
        }
        .with_status());
    }
    let (rows, issues) = read_file(&input.csv, columns);
    let snapshot = if batch_needs_directory(&kind, &rows) {
        Some(state.catalog.directory_for_import().await?)
    } else {
        None
    };
    let _settings = match (&state.catalog, &snapshot) {
        (crate::Catalog::Live(live), Some(_)) => Some(live.connection_settings.lock().await),
        _ => None,
    };
    if snapshot.is_some() && state.catalog.zhibang_url() != context.directory_source {
        return Err(Error(
            StatusCode::SERVICE_UNAVAILABLE,
            "智邦连接已变更，请重新预检".into(),
        ));
    }
    let confirmation = Confirmation {
        id: &id,
        request_digest: &request_digest,
        token,
    };
    let receipt = commit_plan(
        &state.db,
        &context,
        &confirmation,
        &rows,
        issues,
        snapshot.as_deref(),
    )
    .await?;
    Ok(ReceiptResponse {
        actor: identity.username,
        receipt,
    }
    .with_status())
}

struct Confirmation<'a> {
    id: &'a str,
    request_digest: &'a str,
    token: [u8; 32],
}

fn parse_token(raw: &str) -> Result<[u8; 32]> {
    let invalid = || Error::bad("预检凭证无效，请重新预检");
    if raw.len() != 64 || !raw.bytes().all(|byte| byte.is_ascii_hexdigit()) {
        return Err(invalid());
    }
    let mut bytes = [0; 32];
    for (index, byte) in bytes.iter_mut().enumerate() {
        let offset = index * 2;
        *byte = u8::from_str_radix(&raw[offset..offset + 2], 16).map_err(|_| invalid())?;
    }
    Ok(bytes)
}

async fn commit_plan(
    db: &SqlitePool,
    context: &ChangeContext<'_>,
    confirmation: &Confirmation<'_>,
    rows: &[CsvRow],
    issues: Vec<Issue>,
    snapshot: Option<&Snapshot>,
) -> Result<Receipt> {
    let mut transaction = db.begin_with("BEGIN IMMEDIATE").await?;
    let stored = receipt(&mut transaction, context.actor, confirmation.id).await?;
    if let Some(receipt) = replay(stored, context.kind, confirmation.request_digest)? {
        transaction.commit().await?;
        return Ok(receipt);
    }
    let mut plan = build_plan(
        &mut transaction,
        context.kind,
        rows,
        snapshot,
        context.overwrite,
    )
    .await?;
    plan.issues.extend(issues);
    plan.sort_issues();
    let payload = preview_payload(&plan, context, snapshot)?;
    let verified = payload
        .is_some_and(|payload| hmac::verify(&PREVIEW_KEY, &payload, &confirmation.token).is_ok());
    let receipt = if verified {
        plan.write_changes(&mut transaction, context.actor, Some(confirmation.id))
            .await?;
        Receipt {
            batch_id: confirmation.id.to_owned(),
            kind: context.kind.to_owned(),
            status: BatchStatus::Succeeded,
            code: ReceiptCode::Committed,
            message: "导入已完成".to_owned(),
            issues: Vec::new(),
            counts: plan.counts,
        }
    } else {
        Receipt {
            batch_id: confirmation.id.to_owned(),
            kind: context.kind.to_owned(),
            status: BatchStatus::Rejected,
            code: ReceiptCode::PreviewStale,
            message: "文件或相关档案、规则已变更，请重新预检整份文件".to_owned(),
            issues: plan.issues,
            counts: Counts::default(),
        }
    };
    store_receipt(
        &mut transaction,
        context.actor,
        confirmation.request_digest,
        &receipt,
    )
    .await?;
    transaction.commit().await?;
    Ok(receipt)
}

async fn store_receipt(
    conn: &mut SqliteConnection,
    actor: &str,
    request_digest: &str,
    receipt: &Receipt,
) -> Result<()> {
    sqlx::query(
        "INSERT INTO policy_import_batches (actor, batch_id, request_digest, receipt, created_at)
         VALUES (?, ?, ?, ?, ?)",
    )
    .bind(actor)
    .bind(&receipt.batch_id)
    .bind(request_digest)
    .bind(serde_json::to_string(receipt)?)
    .bind(crate::local_time().to_rfc3339())
    .execute(conn)
    .await?;
    Ok(())
}

impl<'a> Plan<'a> {
    fn sort_issues(&mut self) {
        self.issues.sort_by_key(|issue| issue.line);
    }

    async fn write_changes(
        &mut self,
        conn: &mut SqliteConnection,
        actor: &str,
        batch_id: Option<&str>,
    ) -> Result<()> {
        for Change { impact, rule, .. } in self.changes.drain(..) {
            if impact.action == Action::Unchanged && batch_id.is_some() {
                continue;
            }
            let result = match rule {
                Rule::Rebate(rule) => {
                    rebate_gift_rules::upsert_rebate(conn, rule, actor, "import").await
                }
                Rule::Gift(rule) => {
                    rebate_gift_rules::upsert_gift(conn, rule, actor, "import").await
                }
                Rule::Freight(rule) => {
                    rule.write(conn, actor, batch_id.expect("freight import uses a batch"))
                        .await
                }
            };
            result.map_err(|error| row_error(impact.lines[0], error))?;
        }
        Ok(())
    }

    async fn add_change(
        &mut self,
        conn: &mut SqliteConnection,
        lines: Vec<u64>,
        rule: Rule,
        directory: &DirectoryView<'a>,
    ) -> Result<()> {
        let current = match &rule {
            Rule::Rebate(rule) => CurrentRule::Rebate(current_rebate(conn, rule).await?),
            Rule::Gift(rule) => CurrentRule::Gift(
                current_gift(conn, &rule.scope, rule.customer_id, rule.product_id).await?,
            ),
            Rule::Freight(_) => unreachable!("legacy imports have no freight batch"),
        };
        let (mut impact, revision) =
            describe_change(conn, &rule, lines, directory, current, false).await?;
        if impact
            .old_tiers
            .iter()
            .any(|preview| rebate_gift_rules::tier_has_split(&preview.tier))
        {
            for line in impact.lines {
                self.issues.push(Issue {
                    line: Some(line),
                    field: Some(GIFT_RULES[5].to_owned()),
                    code: "split_protected".to_owned(),
                    message: "该商品已有拆分搭赠规则，请到「优惠与规则」中操作".to_owned(),
                });
            }
            return Ok(());
        }
        impact.replaces_entire_group =
            matches!(rule, Rule::Gift(_)) && impact.action == Action::Overwrite;
        self.record_change(impact, rule, revision);
        Ok(())
    }

    fn record_change(&mut self, impact: Impact<'a>, rule: Rule, revision: serde_json::Value) {
        self.counts.count += 1;
        match impact.action {
            Action::Create => self.counts.created += 1,
            Action::Overwrite => self.counts.overwritten += 1,
            Action::Unchanged => self.counts.unchanged += 1,
        }
        self.changes.push(Change {
            impact,
            rule,
            revision,
        });
    }
}

#[derive(FromRow, Serialize)]
struct CurrentRebate {
    id: i64,
    version: i64,
    updated_at: String,
    rate_bps: i64,
    per_unit_cents: Option<i64>,
    #[sqlx(flatten)]
    #[serde(flatten)]
    state: RuleState,
}

#[derive(FromRow, Serialize)]
struct CurrentGift {
    id: i64,
    version: i64,
    updated_at: String,
    no_auto_gift: bool,
    #[sqlx(flatten)]
    #[serde(flatten)]
    state: RuleState,
    tiers_json: String,
}

impl CurrentGift {
    fn tiers(&self) -> Result<Vec<Tier>> {
        let mut tiers: Vec<Tier> = serde_json::from_str(&self.tiers_json)?;
        tiers.sort_by_key(|tier| (tier.buy_unit_id, tier.buy_quantity));
        Ok(tiers)
    }
}

enum CurrentRule {
    Rebate(Option<CurrentRebate>),
    Gift(Option<CurrentGift>),
    Freight(combined::CurrentFreight),
}

async fn current_rebate(
    conn: &mut SqliteConnection,
    rule: &RebateSave,
) -> Result<Option<CurrentRebate>> {
    let coordinate = match rule.scope.as_str() {
        "category" => "scope='category' AND category=?1",
        "customer_all" => "scope='customer_all' AND customer_id=?2",
        _ => "scope='customer_product' AND customer_id=?2 AND product_id=?3",
    };
    let query = format!(
        "SELECT id,version,updated_at,rate_bps,per_unit_cents,enabled,starts_on,ends_on
         FROM rebate_rules WHERE {coordinate} AND type_id=?4 AND COALESCE(unit_id,0)=?5",
    );
    Ok(sqlx::query_as(&query)
        .bind(&rule.category)
        .bind(rule.customer_id)
        .bind(rule.product_id)
        .bind(rule.type_id)
        .bind(rule.unit_id.unwrap_or_default())
        .fetch_optional(conn)
        .await?)
}

async fn current_gift(
    conn: &mut SqliteConnection,
    scope: &str,
    customer_id: Option<i64>,
    product_id: i64,
) -> Result<Option<CurrentGift>> {
    let coordinate = if scope == "all" {
        "scope='all'"
    } else {
        "scope='customer' AND customer_id=?2"
    };
    let query = format!(
        "SELECT id,version,updated_at,no_auto_gift,enabled,starts_on,ends_on,tiers_json
         FROM gift_rules_v2 WHERE {coordinate} AND product_id=?1",
    );
    let mut query = sqlx::query_as(&query).bind(product_id);
    if scope != "all" {
        query = query.bind(customer_id);
    }
    Ok(query.fetch_optional(conn).await?)
}

fn state_json(state: &RuleState, details: Option<serde_json::Value>) -> Result<serde_json::Value> {
    #[derive(Serialize)]
    struct StateWithDetails<'a> {
        #[serde(flatten)]
        state: &'a RuleState,
        #[serde(flatten)]
        details: Option<serde_json::Value>,
    }
    Ok(serde_json::to_value(StateWithDetails { state, details })?)
}

async fn describe_change<'a>(
    conn: &mut SqliteConnection,
    rule: &Rule,
    lines: Vec<u64>,
    directory: &DirectoryView<'a>,
    current: CurrentRule,
    unified: bool,
) -> Result<(Impact<'a>, serde_json::Value)> {
    let mut impact = Impact {
        kind: None,
        scope: String::new(),
        category: None,
        customer_id: None,
        product_id: None,
        type_id: None,
        unit_id: None,
        lines,
        action: Action::Create,
        rule_id: None,
        version: None,
        old_state: None,
        new_state: serde_json::Value::Null,
        replaces_entire_group: false,
        old_tiers: Vec::new(),
        new_tiers: Vec::new(),
    };
    let (kind, revision) = match (rule, current) {
        (Rule::Rebate(rule), CurrentRule::Rebate(current)) => {
            impact.scope.clone_from(&rule.scope);
            impact.category.clone_from(&rule.category);
            impact.customer_id = rule.customer_id;
            impact.product_id = rule.product_id;
            impact.type_id = Some(rule.type_id);
            impact.unit_id = rule.unit_id;
            let state = RuleState::new(rule.enabled, rule.starts_on, rule.ends_on);
            let amounts = |rate_bps, per_unit_cents| {
                unified.then(|| json!({"rate_bps":rate_bps, "per_unit_cents":per_unit_cents}))
            };
            impact.new_state = state_json(&state, amounts(rule.rate_bps, rule.per_unit_cents))?;
            if let Some(current) = &current {
                impact.rule_id = Some(current.id);
                impact.version = Some(current.version);
                impact.old_state = Some(state_json(
                    &current.state,
                    amounts(current.rate_bps, current.per_unit_cents),
                )?);
                impact.action = if current.rate_bps == rule.rate_bps
                    && current.per_unit_cents == rule.per_unit_cents
                    && current.state == state
                {
                    Action::Unchanged
                } else {
                    Action::Overwrite
                };
            }
            ("rebate", serde_json::to_value(current)?)
        }
        (Rule::Gift(rule), CurrentRule::Gift(current)) => {
            impact.scope.clone_from(&rule.scope);
            impact.customer_id = rule.customer_id;
            impact.product_id = Some(rule.product_id);
            let state = RuleState::new(rule.enabled, rule.starts_on, rule.ends_on);
            let arrangement = |no_auto_gift| unified.then(|| json!({"no_auto_gift":no_auto_gift}));
            impact.new_state = state_json(&state, arrangement(rule.no_auto_gift))?;
            impact.new_tiers = rule
                .tiers
                .iter()
                .cloned()
                .map(|tier| directory.tier(tier, rule.product_id, unified))
                .collect();
            if let Some(current) = &current {
                let old_tiers = current.tiers()?;
                impact.rule_id = Some(current.id);
                impact.version = Some(current.version);
                impact.old_state = Some(state_json(
                    &current.state,
                    arrangement(current.no_auto_gift),
                )?);
                impact.action = if current.no_auto_gift == rule.no_auto_gift
                    && current.state == state
                    && old_tiers == rule.tiers
                {
                    Action::Unchanged
                } else {
                    Action::Overwrite
                };
                impact.old_tiers = old_tiers
                    .into_iter()
                    .map(|tier| directory.tier(tier, rule.product_id, unified))
                    .collect();
            }
            ("gift", serde_json::to_value(current)?)
        }
        (Rule::Freight(rule), CurrentRule::Freight(current)) => {
            impact.scope = "customer_product".into();
            impact.customer_id = Some(rule.customer_id);
            impact.product_id = Some(rule.product_id);
            impact.version = current.revision;
            impact.unit_id = Some(rule.unit_id);
            impact.new_state = json!({"unit_id":rule.unit_id,"unit_cents": rule.unit_cents});
            if let Some(unit_cents) = current.unit_cents {
                impact.old_state = Some(json!({"unit_id":rule.unit_id,"unit_cents": unit_cents}));
                impact.action = if unit_cents == rule.unit_cents {
                    Action::Unchanged
                } else {
                    Action::Overwrite
                };
            }
            ("freight", serde_json::to_value(current)?)
        }
        _ => unreachable!("current rule and proposed change have the same kind"),
    };
    impact.kind = unified.then_some(kind);
    let audit_id: Option<i64> = if let Some(id) = impact.rule_id {
        sqlx::query_scalar("SELECT MAX(id) FROM rule_audit WHERE kind=? AND rule_id=?")
            .bind(kind)
            .bind(id)
            .fetch_one(conn)
            .await?
    } else {
        None
    };
    Ok((impact, json!([revision, audit_id])))
}

struct RowValidation<'a> {
    source: &'a CsvRow,
    columns: &'static [&'static str],
    issues: Vec<Issue>,
}

impl<'a> RowValidation<'a> {
    fn new(source: &'a CsvRow, columns: &'static [&'static str]) -> Self {
        Self {
            source,
            columns,
            issues: Vec::new(),
        }
    }

    fn issue(&mut self, index: Option<usize>, code: &str, message: &str) {
        self.issues.push(Issue {
            line: Some(self.source.line()),
            field: index.map(|index| self.columns[index].to_owned()),
            code: code.to_owned(),
            message: message.to_owned(),
        });
    }

    fn check<T>(&mut self, index: usize, result: Result<T>) -> Option<T> {
        match result {
            Ok(value) => Some(value),
            Err(error) => {
                let message = error.1.message;
                let prefix = format!("CSV 第 {} 行：", self.source.line());
                self.issue(
                    Some(index),
                    "invalid_value",
                    message.strip_prefix(&prefix).unwrap_or(&message),
                );
                None
            }
        }
    }

    fn choice<T: Copy>(&mut self, index: usize, choices: &[(&str, T)]) -> Option<T> {
        let value = self.source.text(index);
        if let Some((_, choice)) = choices.iter().find(|(label, _)| *label == value) {
            return Some(*choice);
        }
        let labels: Vec<_> = choices
            .iter()
            .map(|(label, _)| format!("「{label}」"))
            .collect();
        self.issue(
            Some(index),
            "invalid_choice",
            &format!("{}请填写{}", self.columns[index], labels.join("或")),
        );
        None
    }

    fn choice_or<T: Copy>(&mut self, index: usize, default: T, choices: &[(&str, T)]) -> Option<T> {
        if self.source.text(index).is_empty() {
            Some(default)
        } else {
            self.choice(index, choices)
        }
    }

    fn blank(&mut self, indices: &[usize], message: &str) {
        for &index in indices {
            if !self.source.text(index).is_empty() {
                self.issue(Some(index), "must_be_blank", message);
            }
        }
    }

    fn window(&mut self, index: usize) -> Option<Window> {
        let row = self.source;
        let enabled = self.check(index, row.boolean(index, self.columns[index], true));
        let starts_on = self.check(index + 1, row.date(index + 1, self.columns[index + 1]));
        let ends_on = self.check(index + 2, row.date(index + 2, self.columns[index + 2]));
        if matches!((starts_on, ends_on), (Some(Some(start)), Some(Some(end))) if start > end) {
            self.issue(
                Some(index + 2),
                "date_order",
                "生效日期不能晚于截止日期，请修正生效日或截止日",
            );
        }
        Some(Window {
            enabled: enabled?,
            starts_on: starts_on?,
            ends_on: ends_on?,
        })
    }

    fn directory_match(
        &mut self,
        code_index: usize,
        name_index: usize,
        kind: &str,
        names: &HashMap<&str, Vec<i64>>,
        codes: &HashMap<String, Vec<i64>>,
    ) -> Option<i64> {
        let row = self.source;
        match match_directory(
            row.text(code_index),
            row.text(name_index),
            self.columns[name_index],
            kind,
            names,
            codes,
        ) {
            Ok(Some(id)) if rules::valid_id(id) => Some(id),
            Ok(_) => {
                self.issue(
                    Some(code_index),
                    "directory_required",
                    &format!("请填写{}或{kind}编号", self.columns[name_index]),
                );
                None
            }
            Err(problems) => {
                for problem in problems {
                    let index = if problem.name_field {
                        name_index
                    } else {
                        code_index
                    };
                    self.issue(Some(index), problem.code, &problem.message);
                }
                None
            }
        }
    }

    fn customer(&mut self, index: usize, directory: &DirectoryIndex<'_>) -> Option<i64> {
        self.customer_fields(index, index + 1, directory)
    }

    fn customer_fields(
        &mut self,
        code_index: usize,
        name_index: usize,
        directory: &DirectoryIndex<'_>,
    ) -> Option<i64> {
        self.directory_match(
            code_index,
            name_index,
            "客户",
            &directory.customer_names,
            &directory.customer_codes,
        )
    }

    fn product(&mut self, index: usize, directory: &DirectoryIndex<'_>) -> Option<i64> {
        self.product_fields(index, index + 1, directory)
    }

    fn product_fields(
        &mut self,
        code_index: usize,
        name_index: usize,
        directory: &DirectoryIndex<'_>,
    ) -> Option<i64> {
        self.directory_match(
            code_index,
            name_index,
            "商品",
            &directory.product_names,
            &directory.product_codes,
        )
    }

    fn original(&self) -> OriginalRow<'a> {
        OriginalRow {
            line: self.source.line(),
            fields: self
                .columns
                .iter()
                .copied()
                .zip(self.source.fields.iter())
                .collect(),
            customer: None,
            product: None,
            gift_product: None,
            units: None,
        }
    }
}

struct DirectoryView<'a> {
    index: DirectoryIndex<'a>,
    customers: HashMap<i64, &'a crate::Customer>,
    products: HashMap<i64, &'a crate::directory::ProductChoice>,
}

impl<'a> DirectoryView<'a> {
    fn new(snapshot: Option<&'a Snapshot>) -> Self {
        Self {
            index: DirectoryIndex::new(snapshot),
            customers: snapshot
                .into_iter()
                .flat_map(|snapshot| &snapshot.customers)
                .map(|customer| (customer.id, customer))
                .collect(),
            products: snapshot
                .into_iter()
                .flat_map(|snapshot| &snapshot.products)
                .map(|product| (product.id, product))
                .collect(),
        }
    }

    fn customer(&self, id: Option<i64>) -> Option<Matched<'a>> {
        let customer = self.customers.get(&id?)?;
        Some(Matched {
            id: customer.id,
            code: customer.code.as_deref(),
            name: &customer.name,
        })
    }

    fn product(&self, id: Option<i64>) -> Option<Matched<'a>> {
        let product = self.products.get(&id?)?;
        Some(Matched {
            id: product.id,
            code: Some(&product.code),
            name: &product.name,
        })
    }

    fn unit_name(&self, product_id: i64, unit_id: i64) -> Option<&'a str> {
        self.products
            .get(&product_id)?
            .units
            .get(&unit_id)
            .map(String::as_str)
    }

    fn gift_unit_name(&self, product_id: i64, unit_id: i64) -> Option<&'a str> {
        self.products
            .get(&product_id)?
            .gift_units
            .as_ref()?
            .get(&unit_id)
            .map(String::as_str)
    }

    fn tier(&self, tier: Tier, product_id: i64, unified: bool) -> PreviewTier<'a> {
        PreviewTier {
            buy_unit_name: tier
                .buy_unit_id
                .filter(|_| unified)
                .and_then(|id| self.unit_name(product_id, id)),
            gift_unit_name: tier
                .gift_unit_id
                .filter(|_| unified)
                .and_then(|id| self.gift_unit_name(tier.gift_product_id, id)),
            gift_product: self.product(Some(tier.gift_product_id)),
            tier,
        }
    }
}

async fn rebate_row<'a>(
    conn: &mut SqliteConnection,
    validation: &mut RowValidation<'_>,
    directory: &DirectoryView<'a>,
    original: &mut OriginalRow<'a>,
) -> Result<Option<RebateSave>> {
    let row = validation.source;
    let scope = validation.choice(
        0,
        &[
            ("客户类别", "category"),
            ("客户全部商品", "customer_all"),
            ("客户指定商品", "customer_product"),
        ],
    );
    let category = if scope == Some("category") {
        let category = row.text(1);
        if !(1..=120).contains(&category.chars().count()) || category.chars().any(char::is_control)
        {
            validation.issue(
                Some(1),
                "invalid_category",
                "客户类别不能为空，最多 120 字且不含控制字符",
            );
        }
        validation.blank(
            &[2, 3, 4, 5],
            "客户类别规则请将客户编号、客户名称、销售商品编号和销售商品名称留空",
        );
        Some(category.to_owned())
    } else {
        if scope == Some("customer_all") {
            validation.blank(&[1], "客户全部商品规则请将客户类别留空");
            validation.blank(
                &[4, 5],
                "客户全部商品规则请将销售商品编号和销售商品名称留空",
            );
        } else if scope == Some("customer_product") {
            validation.blank(&[1], "客户指定商品规则请将客户类别留空");
        }
        None
    };
    let customer_id = match scope {
        Some("customer_all" | "customer_product") => validation.customer(2, &directory.index),
        _ => None,
    };
    let product_id = if scope == Some("customer_product") {
        validation.product(4, &directory.index)
    } else {
        None
    };
    original.customer = directory.customer(customer_id);
    original.product = directory.product(product_id);
    let type_id = match rebate_types::type_id(conn, row.text(6)).await {
        Ok(id) => Some(id),
        Err(error) if error.0.is_client_error() => {
            validation.issue(
                Some(6),
                "rebate_type_not_found",
                "返利种类不存在，请填写「返利种类管理」中已有的名称",
            );
            None
        }
        Err(error) => return Err(error),
    };
    let per_unit = validation.choice(7, &[("成交额比例", false), ("销售单位定额", true)]);
    let (rate_bps, per_unit_cents) = match per_unit {
        Some(false) => (
            validation.check(8, row.amount(8, "返利比例（%）", 10_000)),
            None,
        ),
        Some(true) => (
            Some(0),
            validation.check(8, row.amount(8, "每销售单位返利（元）", 1_000_000)),
        ),
        None => (None, None),
    };
    if matches!(scope, Some("category" | "customer_all")) {
        let message = "客户类别和客户全部商品只支持正常返利的成交额比例";
        if type_id.is_some_and(|id| id != rebate_types::NORMAL) {
            validation.issue(Some(6), "scope_rebate_type", message);
        }
        if per_unit == Some(true) {
            validation.issue(Some(7), "scope_rebate_method", message);
        }
    }
    let window = validation.window(9);
    if !validation.issues.is_empty() {
        return Ok(None);
    }
    let (Some(scope), Some(type_id), Some(rate_bps), Some(window)) =
        (scope, type_id, rate_bps, window)
    else {
        return Ok(None);
    };
    let rule = RebateSave {
        scope: scope.to_owned(),
        category,
        customer_id,
        product_id,
        unit_id: None,
        type_id,
        rate_bps,
        per_unit_cents,
        enabled: window.enabled,
        starts_on: window.starts_on,
        ends_on: window.ends_on,
    };
    if let Err(error) = checked_rebate(&rule) {
        validation.issue(None, "invalid_rule", &error.1.message);
        return Ok(None);
    }
    Ok(Some(rule))
}

fn gift_row<'a>(
    validation: &mut RowValidation<'_>,
    directory: &DirectoryView<'a>,
    original: &mut OriginalRow<'a>,
) -> Option<GiftSave> {
    let scope = validation.choice(0, &[("所有客户", "all"), ("指定客户", "customer")]);
    let customer_id = match scope {
        Some("all") => {
            validation.blank(&[1, 2], "所有客户规则请将客户编号和客户名称留空");
            None
        }
        Some("customer") => validation.customer(1, &directory.index),
        _ => None,
    };
    let product_id = validation.product(3, &directory.index);
    original.customer = directory.customer(customer_id);
    original.product = directory.product(product_id);
    let no_auto_gift = validation.choice(5, &[("按本页档位赠送", false), ("不自动搭赠", true)]);
    let window = validation.window(13);
    let tier = match no_auto_gift {
        Some(true) => {
            validation.blank(&[6, 7, 8, 9, 10, 11, 12], "「不自动搭赠」时请将买入门槛、赠品商品编号、赠品商品名称、每档赠送数量、规则名称、赠送方式和触发次数留空");
            None
        }
        Some(false) => gift_tier(validation, directory, original),
        None => None,
    };
    if !validation.issues.is_empty() {
        return None;
    }
    let window = window?;
    Some(GiftSave {
        scope: scope?.to_owned(),
        customer_id,
        product_id: product_id?,
        no_auto_gift: no_auto_gift?,
        enabled: window.enabled,
        starts_on: window.starts_on,
        ends_on: window.ends_on,
        tiers: tier.into_iter().collect(),
    })
}

fn gift_tier<'a>(
    validation: &mut RowValidation<'_>,
    directory: &DirectoryView<'a>,
    original: &mut OriginalRow<'a>,
) -> Option<Tier> {
    let row = validation.source;
    let buy_quantity = validation.check(6, row.quantity(6, "买入门槛"));
    let gift_product_id = validation.product(7, &directory.index);
    original.gift_product = directory.product(gift_product_id);
    let gift_quantity = validation.check(9, row.quantity(9, "每档赠送数量"));
    let label = row.text(10);
    if !(1..=120).contains(&label.chars().count()) || label.chars().any(char::is_control) {
        validation.issue(
            Some(10),
            "invalid_label",
            "规则名称必须为 1 至 120 个字符且不含控制字符",
        );
    }
    let repeat = validation.choice(11, &[("每满门槛赠一次", true), ("达标只赠一次", false)]);
    let max_uses = if row.text(12).is_empty() {
        None
    } else {
        validation.check(12, row.quantity(12, "单订单最多触发次数"))
    };
    if repeat == Some(false) && !row.text(12).is_empty() {
        validation.issue(
            Some(12),
            "tier_limit_requires_repeat",
            "只有循环赠送可以填写单订单最多触发次数",
        );
    }
    Some(Tier {
        buy_quantity: buy_quantity?,
        gift_product_id: gift_product_id?,
        gift_quantity: gift_quantity?,
        label: label.to_owned(),
        repeat: repeat?,
        max_uses,
        buy_unit_id: None,
        gift_unit_id: None,
        split: None,
    })
}

struct Group {
    lines: Vec<u64>,
    rule: GiftSave,
}

impl Group {
    fn add_row(&mut self, validation: &mut RowValidation<'_>, mut rule: GiftSave) {
        let first = self.lines[0];
        for (index, matches) in [
            (5, self.rule.no_auto_gift == rule.no_auto_gift),
            (13, self.rule.enabled == rule.enabled),
            (14, self.rule.starts_on == rule.starts_on),
            (15, self.rule.ends_on == rule.ends_on),
        ] {
            if !matches {
                validation.issue(
                    Some(index),
                    "gift_group_mismatch",
                    &format!(
                        "同一搭赠规则的启用状态、生效区间与安排必须一致，请与第 {first} 行核对"
                    ),
                );
            }
        }
        if self.rule.no_auto_gift && rule.no_auto_gift {
            validation.issue(
                Some(5),
                "duplicate_no_auto_gift",
                &format!("同一搭赠规则只能填写一行「不自动搭赠」，第 {first} 行已填写"),
            );
        }
        if let Some(tier) = rule.tiers.pop() {
            if self.rule.tiers.len() >= 25 {
                validation.issue(
                    Some(6),
                    "too_many_tiers",
                    "同一商品最多 25 档，并且买入门槛不能重复",
                );
            }
            if let Some(index) = self
                .rule
                .tiers
                .iter()
                .position(|old| old.buy_quantity == tier.buy_quantity)
            {
                let line = self.lines[index];
                validation.issue(
                    Some(6),
                    "duplicate_tier",
                    &format!("同一商品最多 25 档，并且买入门槛不能重复，请核对第 {line} 行"),
                );
            }
            if validation.issues.is_empty() {
                self.rule.tiers.push(tier);
            }
        }
        if validation.issues.is_empty() {
            self.lines.push(validation.source.line());
        }
    }
}

async fn build_plan<'a>(
    conn: &mut SqliteConnection,
    kind: &str,
    rows: &'a [CsvRow],
    snapshot: Option<&'a Snapshot>,
    overwrite: bool,
) -> Result<Plan<'a>> {
    if kind == combined::KIND {
        return combined::build_plan(conn, rows, snapshot, overwrite).await;
    }
    let columns = batch_columns(kind)?;
    let directory = DirectoryView::new(snapshot);
    let mut plan = Plan {
        row_count: rows.len(),
        ..Plan::default()
    };
    let mut rebates = BTreeMap::new();
    let mut gifts = BTreeMap::new();
    for row in rows {
        let mut validation = RowValidation::new(row, columns);
        let mut original = validation.original();
        if kind == "rebate-rules" {
            if let Some(rule) = rebate_row(conn, &mut validation, &directory, &mut original).await?
            {
                let key = (
                    rule.scope.clone(),
                    rule.category.clone(),
                    rule.customer_id,
                    rule.product_id,
                    rule.type_id,
                );
                match rebates.entry(key) {
                    Entry::Vacant(entry) => {
                        entry.insert((row.line(), rule));
                    }
                    Entry::Occupied(entry) => {
                        let first = entry.get().0;
                        validation.issue(
                            Some(0),
                            "duplicate_rebate",
                            &format!(
                                "同一返利规则的适用范围与客户/商品/类别重复，请核对第 {first} 行"
                            ),
                        );
                    }
                }
            }
        } else if let Some(rule) = gift_row(&mut validation, &directory, &mut original) {
            let key = (rule.scope.clone(), rule.customer_id, rule.product_id);
            match gifts.entry(key) {
                Entry::Vacant(entry) => {
                    entry.insert(Group {
                        lines: vec![row.line()],
                        rule,
                    });
                }
                Entry::Occupied(mut entry) => {
                    entry.get_mut().add_row(&mut validation, rule);
                }
            }
        }
        plan.issues.extend(validation.issues);
        plan.rows.push(original);
    }
    let mut rebates: Vec<_> = rebates.into_values().collect();
    rebates.sort_by_key(|(line, _)| *line);
    for (line, rule) in rebates {
        plan.add_change(conn, vec![line], Rule::Rebate(rule), &directory)
            .await?;
    }
    for (_, mut group) in gifts {
        if let Err(error) = checked_gift(&mut group.rule) {
            plan.issues.push(Issue {
                line: Some(group.lines[0]),
                field: None,
                code: "invalid_rule".to_owned(),
                message: error.1.message,
            });
            continue;
        }
        plan.add_change(conn, group.lines, Rule::Gift(group.rule), &directory)
            .await?;
    }
    Ok(plan)
}

pub(super) async fn import_legacy_unified(
    conn: &mut SqliteConnection,
    kind: &str,
    rows: &[CsvRow],
    snapshot: Option<&Snapshot>,
    actor: &str,
) -> Result<usize> {
    let mut plan = build_plan(conn, kind, rows, snapshot, false).await?;
    plan.sort_issues();
    if let Some(issue) = plan.issues.first() {
        let line = issue.line.unwrap_or(1);
        if issue.code == "split_protected" {
            return Err(row_error(line, Error::conflict(&issue.message)));
        }
        return Err(line_error(line, &issue.message));
    }
    plan.write_changes(conn, actor, None).await?;
    Ok(plan.counts.count)
}
