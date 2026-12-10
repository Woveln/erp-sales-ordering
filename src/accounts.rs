use super::{AppState, Error, Identity, Result, auth, rules};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use serde_json::json;
use sqlx::SqlitePool;

pub(super) const BUILTIN_ADMIN: &str = "admin";

#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum Role {
    Admin,
    ReviewFinance,
    Customer,
}

impl Role {
    pub(super) fn as_str(self) -> &'static str {
        match self {
            Self::Admin => "admin",
            Self::ReviewFinance => "review_finance",
            Self::Customer => "customer",
        }
    }

    fn parse(value: &str) -> Result<Self> {
        match value {
            "admin" => Ok(Self::Admin),
            "review_finance" => Ok(Self::ReviewFinance),
            "customer" => Ok(Self::Customer),
            _ => Err(Error::bad("人员角色无效")),
        }
    }
}

#[derive(Clone, Serialize)]
pub(super) struct Account {
    pub(super) username: String,
    pub(super) role: Role,
    pub(super) customer_id: Option<i64>,
    pub(super) customer_name: Option<String>,
    pub(super) created_by: Option<String>,
    pub(super) created_at: Option<String>,
    pub(super) builtin: bool,
    #[serde(skip_serializing)]
    pub(super) password_hash: Option<String>,
}

impl Account {
    fn builtin_admin() -> Self {
        Self {
            username: BUILTIN_ADMIN.into(),
            role: Role::Admin,
            customer_id: None,
            customer_name: None,
            created_by: None,
            created_at: None,
            builtin: true,
            password_hash: None,
        }
    }
}

type Row = (
    String,
    String,
    Option<i64>,
    Option<String>,
    Option<String>,
    Option<String>,
    Option<String>,
);

fn row_to_account(row: Row) -> Result<Account> {
    Ok(Account {
        username: row.0,
        role: Role::parse(&row.1)?,
        customer_id: row.2,
        customer_name: row.3,
        password_hash: row.4,
        created_at: row.5,
        created_by: row.6,
        builtin: false,
    })
}

const SELECT: &str = "SELECT username, role, customer_id, customer_name, password_hash, created_at, created_by FROM accounts";

pub(super) async fn find(db: &SqlitePool, username: &str) -> Result<Option<Account>> {
    sqlx::query_as::<_, Row>(&format!("{SELECT} WHERE username=?"))
        .bind(username)
        .fetch_optional(db)
        .await?
        .map(row_to_account)
        .transpose()
}

pub(super) async fn list(db: &SqlitePool) -> Result<Vec<Account>> {
    let rows = sqlx::query_as::<_, Row>(&format!(
        "{SELECT} ORDER BY CASE role WHEN 'admin' THEN 0 WHEN 'review_finance' THEN 1 ELSE 2 END, username"
    ))
    .fetch_all(db)
    .await?;
    let mut accounts = vec![Account::builtin_admin()];
    for row in rows {
        let account = row_to_account(row)?;
        // 早期 admin_members 里可能登记过 admin，内置管理员只展示一次。
        if account.username.eq_ignore_ascii_case(BUILTIN_ADMIN) {
            continue;
        }
        accounts.push(account);
    }
    Ok(accounts)
}

pub(super) async fn admin_members(db: &SqlitePool) -> Result<Vec<String>> {
    Ok(
        sqlx::query_scalar("SELECT username FROM accounts WHERE role='admin' ORDER BY username")
            .fetch_all(db)
            .await?,
    )
}

/// 事务内重读角色：与声明校验共用同一连接，避免二次取池连接看到不同快照。
pub(super) async fn roles_on(
    conn: &mut sqlx::SqliteConnection,
    username: &str,
) -> Result<(bool, bool)> {
    let row: Option<(String,)> = sqlx::query_as("SELECT role FROM accounts WHERE username=?")
        .bind(username)
        .fetch_optional(&mut *conn)
        .await?;
    Ok(match row.as_ref().map(|(role,)| role.as_str()) {
        Some("admin") => (true, false),
        Some("review_finance") => (false, true),
        _ => (false, false),
    })
}

/// 会话角色以数据库为准：token 来自智邦的账号按 accounts 表授予管理员或审核/财务角色。
pub(super) async fn roles(db: &SqlitePool, username: &str) -> Result<(bool, bool)> {
    Ok(match find(db, username).await? {
        Some(account) => (
            account.role == Role::Admin,
            account.role == Role::ReviewFinance,
        ),
        None => (false, false),
    })
}

fn checked_username(value: &str) -> Result<String> {
    let name = value.trim();
    if name.is_empty() || name.chars().count() > 200 || name.chars().any(char::is_control) {
        return Err(Error::bad("请输入有效的登录名：1 至 200 个字符"));
    }
    if name.eq_ignore_ascii_case(BUILTIN_ADMIN) {
        return Err(Error::bad("内置管理员 admin 已存在，无需重复添加"));
    }
    Ok(name.to_owned())
}

fn checked_customer_name(value: &str) -> Result<String> {
    let name = value.trim();
    if name.is_empty() || name.chars().count() > 200 || name.chars().any(char::is_control) {
        return Err(Error::bad("请输入有效的客户名称：1 至 200 个字符"));
    }
    Ok(name.to_owned())
}

pub(super) const MIN_PASSWORD_CHARS: usize = 8;
pub(super) const MAX_PASSWORD_CHARS: usize = 128;

fn checked_password(value: &str) -> Result<&str> {
    let chars = value.chars().count();
    if !(MIN_PASSWORD_CHARS..=MAX_PASSWORD_CHARS).contains(&chars) {
        return Err(Error::bad("客户登录密码须为 8 到 128 个字符"));
    }
    Ok(value)
}

pub(super) async fn insert(
    db: &SqlitePool,
    username: &str,
    role: Role,
    customer_id: Option<i64>,
    customer_name: Option<&str>,
    password: Option<&str>,
    created_by: &str,
) -> Result<Account> {
    let username = checked_username(username)?;
    if find(db, &username).await?.is_some() {
        return Err(Error::conflict("该登录名已存在"));
    }
    let (customer_id, customer_name, password_hash) = match role {
        Role::Customer => {
            let customer_id = customer_id
                .filter(|id| rules::valid_id(*id))
                .ok_or_else(|| Error::bad("请选择要绑定登录账号的客户"))?;
            let customer_name =
                checked_customer_name(customer_name.ok_or_else(|| Error::bad("请填写客户名称"))?)?;
            let password =
                checked_password(password.ok_or_else(|| Error::bad("请设置客户登录密码"))?)?;
            let taken: bool =
                sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM accounts WHERE customer_id=?)")
                    .bind(customer_id)
                    .fetch_one(db)
                    .await?;
            if taken {
                return Err(Error::conflict("该客户已绑定其他登录账号"));
            }
            (
                Some(customer_id),
                Some(customer_name),
                Some(auth::hash_password(password)?),
            )
        }
        Role::Admin | Role::ReviewFinance => (None, None, None),
    };
    sqlx::query(
        "INSERT INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by)
         VALUES(?,?,?,?,?,?,?)",
    )
    .bind(&username)
    .bind(role.as_str())
    .bind(customer_id)
    .bind(customer_name.as_deref())
    .bind(password_hash.as_deref())
    .bind(
        chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Millis, true),
    )
    .bind(created_by)
    .execute(db)
    .await?;
    find(db, &username)
        .await?
        .ok_or_else(|| Error::missing("账号不存在"))
}

pub(super) async fn delete(db: &SqlitePool, username: &str) -> Result<u64> {
    Ok(sqlx::query("DELETE FROM accounts WHERE username=?")
        .bind(username.trim())
        .execute(db)
        .await?
        .rows_affected())
}

pub(super) async fn set_password(db: &SqlitePool, username: &str, password: &str) -> Result<()> {
    let password = checked_password(password)?;
    sqlx::query("UPDATE accounts SET password_hash=? WHERE username=? AND role='customer'")
        .bind(auth::hash_password(password)?)
        .bind(username.trim())
        .execute(db)
        .await?;
    Ok(())
}

fn require_admin(identity: &Identity) -> Result<()> {
    auth::permitted(identity.admin)
}

pub(super) async fn list_accounts(
    identity: Identity,
    State(state): State<AppState>,
) -> Result<Json<serde_json::Value>> {
    require_admin(&identity)?;
    Ok(Json(json!({ "accounts": list(&state.db).await? })))
}

#[derive(Deserialize)]
pub(super) struct CreateAccount {
    role: Role,
    username: String,
    customer_id: Option<i64>,
    customer_name: Option<String>,
    password: Option<String>,
}

pub(super) async fn create_account(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<CreateAccount>,
) -> Result<(StatusCode, Json<serde_json::Value>)> {
    require_admin(&identity)?;
    let account = insert(
        &state.db,
        &input.username,
        input.role,
        input.customer_id,
        input.customer_name.as_deref(),
        input.password.as_deref(),
        &identity.username,
    )
    .await?;
    Ok((StatusCode::CREATED, Json(json!({ "account": account }))))
}

pub(super) async fn delete_account(
    identity: Identity,
    State(state): State<AppState>,
    Path(username): Path<String>,
) -> Result<StatusCode> {
    require_admin(&identity)?;
    let username = username.trim();
    if username.eq_ignore_ascii_case(BUILTIN_ADMIN) {
        return Err(Error::bad("内置管理员 admin 不能删除"));
    }
    if username.eq_ignore_ascii_case(&identity.username) {
        return Err(Error::bad("不能删除当前登录账号"));
    }
    if delete(&state.db, username).await? == 0 {
        return Err(Error::missing("账号不存在"));
    }
    state.auth.revoke_username(username).await;
    Ok(StatusCode::NO_CONTENT)
}

#[derive(Deserialize)]
pub(super) struct PasswordInput {
    password: String,
}

pub(super) async fn reset_password(
    identity: Identity,
    State(state): State<AppState>,
    Path(username): Path<String>,
    Json(input): Json<PasswordInput>,
) -> Result<StatusCode> {
    require_admin(&identity)?;
    let username = username.trim();
    let account = find(&state.db, username)
        .await?
        .ok_or_else(|| Error::missing("账号不存在"))?;
    if account.role != Role::Customer {
        return Err(Error::bad("只能重置客户账号的登录密码"));
    }
    set_password(&state.db, username, &input.password).await?;
    state.auth.revoke_username(username).await;
    Ok(StatusCode::NO_CONTENT)
}
