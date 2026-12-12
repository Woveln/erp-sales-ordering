use super::*;
use rust_xlsxwriter::{Format, Workbook};

#[tokio::test]
async fn xlsx_template_libreoffice_resave_keeps_blank_import_and_download_contract() {
    let (router, cookie, db, _) = admin_app().await;
    let request = account_request(
        axum::http::Method::GET,
        &format!("{COMBINED_PATH}/template.xlsx"),
        Some(&cookie),
        &[&URL_SAFE_NO_PAD.encode(TEST_ADMIN)],
        None,
    );
    let response = router.clone().oneshot(request).await.unwrap();
    assert_eq!(response.status(), StatusCode::OK);
    let original = response.into_body().collect().await.unwrap().to_bytes();
    let mut variants = vec![original.to_vec()];
    if let Some(bytes) = resave(&original, "blank-template") {
        variants.push(bytes);
    }
    for bytes in variants {
        let (status, body) = parse_bytes(&router, &cookie, bytes).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let mut reader = csv::Reader::from_reader(body["csv"].as_str().unwrap().as_bytes());
        assert_eq!(reader.headers().unwrap().len(), 27);
        assert_eq!(reader.records().count(), 0);
        assert_eq!(counts(&db).await, (0, 0, 0, 0));
    }
}

async fn parse_bytes(router: &Router, cookie: &str, bytes: Vec<u8>) -> (StatusCode, Value) {
    let mut request = account_request(
        axum::http::Method::POST,
        &format!("{COMBINED_PATH}/parse-xlsx"),
        Some(cookie),
        &[&URL_SAFE_NO_PAD.encode(TEST_ADMIN)],
        None,
    );
    *request.body_mut() = Body::from(bytes);
    status_json(router.clone().oneshot(request).await.unwrap()).await
}

fn resave(bytes: &[u8], name: &str) -> Option<Vec<u8>> {
    let binary = std::env::var("XLSX83_SOFFICE").ok()?;
    let root = PathBuf::from(
        std::env::var("XLSX83_FORMAT_ARTIFACTS").expect("artifact directory required"),
    );
    let input = root.join("input");
    let output = root.join("lo");
    std::fs::create_dir_all(&input).unwrap();
    std::fs::create_dir_all(&output).unwrap();
    let path = input.join(format!("{name}.xlsx"));
    std::fs::write(&path, bytes).unwrap();
    let profile = format!(
        "-env:UserInstallation=file://{}",
        root.join(format!("profile-{name}")).display()
    );
    let result = std::process::Command::new(binary)
        .args([
            profile.as_str(),
            "--headless",
            "--convert-to",
            "xlsx",
            "--outdir",
        ])
        .arg(&output)
        .arg(&path)
        .output()
        .unwrap();
    assert!(
        result.status.success(),
        "{}",
        String::from_utf8_lossy(&result.stderr)
    );
    Some(std::fs::read(output.join(format!("{name}.xlsx"))).unwrap())
}

#[tokio::test]
async fn xlsx_formats_preview_actual_impacts_and_reject_time_without_writes() {
    let (router, cookie, db, _) = admin_app().await;
    let request = account_request(
        axum::http::Method::GET,
        &format!("{COMBINED_PATH}/template"),
        Some(&cookie),
        &[],
        None,
    );
    let bytes = router
        .clone()
        .oneshot(request)
        .await
        .unwrap()
        .into_body()
        .collect()
        .await
        .unwrap()
        .to_bytes();
    let text = std::str::from_utf8(&bytes)
        .unwrap()
        .trim_start_matches('\u{feff}');
    let headers: Vec<_> = text.lines().next().unwrap().split(',').collect();
    for (name, rebate, freight, expected_rate, expected_freight, error_column) in [
        (
            "e-positive",
            Some("0.00;[Red]-0.00%"),
            None,
            Some(25),
            None,
            None,
        ),
        (
            "e-lo-escaped",
            Some(r"0.00;[RED]\-0.00%"),
            None,
            Some(25),
            None,
            None,
        ),
        (
            "e-percentage",
            Some("0.00%;[Red]-0.00"),
            None,
            Some(2500),
            None,
            None,
        ),
        ("i-plain", None, Some("0.00"), None, Some(50), None),
        ("i-time", None, Some("h:mm"), None, None, Some(9)),
        (
            "i-builtin-time",
            None,
            Some("builtin20"),
            None,
            None,
            Some(9),
        ),
        (
            "combined-good",
            Some("0.00;[Red]-0.00%"),
            Some("0.00"),
            Some(25),
            Some(50),
            None,
        ),
        (
            "combined-time",
            Some("0.00;[Red]-0.00%"),
            Some("h:mm"),
            None,
            None,
            Some(9),
        ),
        ("e-condition", Some("[>=1]0%;0"), None, None, None, Some(5)),
    ] {
        let mut workbook = Workbook::new();
        let sheet = workbook.add_worksheet();
        sheet.set_name("导入表").unwrap();
        for (column, title) in headers.iter().enumerate() {
            sheet.write_string(0, column as u16, *title).unwrap();
        }
        sheet.write_string(6, 0, "禾川商贸（演示）").unwrap();
        sheet.write_string(6, 1, "荞麦窝窝头").unwrap();
        sheet.write_string(6, 2, "全部单位").unwrap();
        if let Some(format) = rebate {
            sheet
                .write_number_with_format(6, 4, 0.25, &Format::new().set_num_format(format))
                .unwrap();
        }
        if let Some(format) = freight {
            let format = if format == "builtin20" {
                Format::new().set_num_format_index(20)
            } else {
                Format::new().set_num_format(format)
            };
            sheet.write_number_with_format(6, 8, 0.5, &format).unwrap();
        }
        if error_column.is_some() {
            sheet.write_string(1, 0, "禾川商贸（演示）").unwrap();
            sheet.write_string(1, 1, "荞麦窝窝头").unwrap();
            sheet.write_string(1, 2, "全部单位").unwrap();
            sheet.write_number(1, 8, 0).unwrap();
        }
        let bytes = workbook.save_to_buffer().unwrap();
        let mut variants = vec![("constructed", bytes.clone())];
        if let Some(bytes) = resave(&bytes, name) {
            variants.push(("LibreOffice", bytes));
        }
        for (source, bytes) in variants {
            let (status, body) = parse_bytes(&router, &cookie, bytes).await;
            if let Some(column) = error_column {
                assert_eq!(status, StatusCode::BAD_REQUEST, "{name} {source}: {body}");
                assert!(body.get("csv").is_none(), "{body}");
                let message = body["error"].as_str().unwrap();
                assert!(
                    message.contains(&format!("第 7 行第 {column} 列")),
                    "{message}"
                );
                assert!(
                    message.contains(if column == 9 {
                        "每单位运费（元）"
                    } else {
                        "返利比例（%）"
                    }),
                    "{message}"
                );
            } else {
                assert_eq!(status, StatusCode::OK, "{name} {source}: {body}");
                let csv = body["csv"].as_str().unwrap();
                let row = csv::Reader::from_reader(csv.as_bytes())
                    .records()
                    .nth(5)
                    .unwrap()
                    .unwrap();
                if expected_rate == Some(25) {
                    assert_eq!(&row[4], "0.25");
                }
                let preview = preview(&router, &cookie, COMBINED_PATH, csv).await;
                assert_eq!(preview["issues"], json!([]), "{name} {source}: {preview}");
                assert!(preview["preview_token"].as_str().is_some(), "{preview}");
                assert_eq!(preview["rows"][0]["line"], 7, "{preview}");
                let impacts = preview["impacts"].as_array().unwrap();
                assert_eq!(
                    impacts.len(),
                    usize::from(expected_rate.is_some()) + usize::from(expected_freight.is_some()),
                    "{preview}"
                );
                if let Some(rate) = expected_rate {
                    assert!(
                        impacts
                            .iter()
                            .any(|impact| impact["new_state"]["rate_bps"] == rate),
                        "{preview}"
                    );
                }
                if let Some(freight) = expected_freight {
                    assert!(
                        impacts
                            .iter()
                            .any(|impact| impact["new_state"]["unit_cents"] == freight),
                        "{preview}"
                    );
                }
            }
            assert_eq!(counts(&db).await, (0, 0, 0, 0));
            assert_eq!(
                sqlx::query_scalar::<_, i64>("SELECT count(*) FROM customer_product_freight")
                    .fetch_one(&db)
                    .await
                    .unwrap(),
                0
            );
        }
    }
}
