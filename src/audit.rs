use super::{Json, Result, Value, json, local_time};
use std::{future::Future, time::Instant};

tokio::task_local! {
    static ORDER_ID: String;
}

fn emit(event: &str, fields: Value) {
    eprintln!(
        "{}",
        json!({"time": local_time().to_rfc3339(), "event": event, "data": fields})
    );
}

pub(super) async fn order(
    operation: &str,
    id: String,
    work: impl Future<Output = Result<Json<Value>>>,
) -> Result<Json<Value>> {
    let started = Instant::now();
    emit(
        "order.start",
        json!({"operation": operation, "order_id": id}),
    );
    let result = ORDER_ID.scope(id.clone(), work).await;
    let elapsed = started.elapsed().as_millis() as u64;
    match &result {
        Ok(Json(value)) => emit(
            "order.result",
            json!({
                "operation": operation, "order_id": id, "order_number": value["order"]["number"],
                "state": value["order"]["state"], "contract_number": value["order"]["zhibang_number"],
                "status": 200, "elapsed_ms": elapsed,
            }),
        ),
        Err(error) => emit(
            "order.result",
            json!({
                "operation": operation, "order_id": id, "status": error.0.as_u16(), "elapsed_ms": elapsed,
            }),
        ),
    }
    result
}

pub(super) fn contract(number: &str, stage: &str, outcome: &str) {
    emit(
        "contract.progress",
        json!({
            "order_id": ORDER_ID.try_with(Clone::clone).ok(), "order_number": number,
            "stage": stage, "outcome": outcome,
        }),
    );
}

/// 价格方案手动同步审计：记录操作人、结果、解析/跳过条数与耗时。
pub(super) fn scheme_sync(
    username: &str,
    outcome: &str,
    parsed: Option<usize>,
    skipped: Option<usize>,
    elapsed_ms: u64,
) {
    emit(
        "price_scheme.sync",
        json!({
            "username": username, "outcome": outcome,
            "parsed": parsed, "skipped": skipped, "elapsed_ms": elapsed_ms,
        }),
    );
}

pub(super) fn zhibang(
    path: &str,
    http: Option<u16>,
    code: Option<i64>,
    result: &str,
    started: Instant,
) {
    emit(
        "zhibang.response",
        json!({
            "order_id": ORDER_ID.try_with(Clone::clone).ok(), "endpoint": path,
            "http_status": http, "erp_code": code, "result": result,
            "elapsed_ms": started.elapsed().as_millis() as u64,
        }),
    );
}
