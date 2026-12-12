use super::*;
use rust_xlsxwriter::{ExcelDateTime, Formula};
use std::io::Write;

fn workbook() -> Workbook {
    let mut workbook = Workbook::new();
    let sheet = workbook.add_worksheet();
    sheet.set_name("导入表").unwrap();
    for (column, name) in COLUMNS.iter().enumerate() {
        sheet.write_string(0, column as u16, *name).unwrap();
    }
    workbook
}

fn convert_workbook(workbook: &mut Workbook) -> String {
    convert(&workbook.save_to_buffer().unwrap()).unwrap()
}

fn records(csv: &str) -> Vec<csv::StringRecord> {
    csv::Reader::from_reader(csv.as_bytes())
        .records()
        .map(|row| row.unwrap())
        .collect()
}

fn rewrite(bytes: &[u8], name: &str, replacement: &str) -> Vec<u8> {
    let mut input = zip::ZipArchive::new(Cursor::new(bytes)).unwrap();
    let mut output = zip::ZipWriter::new(Cursor::new(Vec::new()));
    for index in 0..input.len() {
        let mut entry = input.by_index(index).unwrap();
        let mut data = Vec::new();
        entry.read_to_end(&mut data).unwrap();
        output
            .start_file(
                entry.name().unwrap(),
                zip::write::SimpleFileOptions::default(),
            )
            .unwrap();
        output
            .write_all(if entry.name().unwrap() == name {
                replacement.as_bytes()
            } else {
                &data
            })
            .unwrap();
    }
    output.finish().unwrap().into_inner()
}

#[test]
fn template_roundtrip_is_blank_and_has_guidance_and_validations() {
    let bytes = template_bytes(&["正常返利".into(), "虚构陈列费".into()]).unwrap();
    let csv = convert(&bytes).unwrap();
    assert!(records(&csv).is_empty());
    assert_eq!(csv.trim_end(), COLUMNS.join(","));
    let mut archive = zip::ZipArchive::new(Cursor::new(bytes.as_slice())).unwrap();
    let sheet = xml(&mut archive, "xl/worksheets/sheet1.xml").unwrap();
    assert!(sheet.contains("state=\"frozen\""));
    assert!(sheet.contains("C2:C1001"));
    assert!(sheet.contains("H2:H1001"));
    assert!(sheet.contains("全部单位"));
    assert!(sheet.contains("默认单位"));
    let workbook = xml(&mut archive, "xl/workbook.xml").unwrap();
    assert!(workbook.contains("填写说明"));
    assert!(workbook.contains("虚构示例（不导入）"));
    if let Ok(path) = std::env::var("XLSX83_TEMPLATE_PATH") {
        std::fs::write(path, &bytes).unwrap();
    }
}

#[test]
fn preserves_blank_rows_zero_codes_dates_and_percentages() {
    let mut workbook = workbook();
    let sheet = workbook.worksheet_from_index(0).unwrap();
    sheet.write_string(2, 0, "虚构客户").unwrap();
    sheet.write_string(2, 9, "0000123").unwrap();
    sheet
        .write_number_with_format(2, 10, 12, &Format::new().set_num_format("00000"))
        .unwrap();
    sheet.write_number(2, 8, 0).unwrap();
    sheet
        .write_number_with_format(2, 4, 0.025, &Format::new().set_num_format("0.0%"))
        .unwrap();
    sheet
        .write_datetime_with_format(
            2,
            17,
            ExcelDateTime::parse_from_str("2026-12-13").unwrap(),
            &Format::new().set_num_format("yyyy-mm-dd"),
        )
        .unwrap();
    let csv = convert_workbook(&mut workbook);
    let rows = records(&csv);
    assert!(rows[0].iter().all(str::is_empty));
    assert_eq!(&rows[1][9], "0000123");
    assert_eq!(&rows[1][10], "00012");
    assert_eq!(&rows[1][8], "0");
    assert_eq!(&rows[1][3], "");
    assert_eq!(&rows[1][4], "2.5");
    assert_eq!(&rows[1][17], "2026-12-13");
    let parsed = super::super::parse(&csv, &COLUMNS).unwrap();
    assert_eq!(parsed[0].line, 3);
}

#[test]
fn reads_only_named_import_sheet_and_accepts_1000_rows() {
    let mut workbook = Workbook::new();
    workbook
        .add_worksheet()
        .set_name("其他页")
        .unwrap()
        .write_formula(0, 0, Formula::new("=1+1"))
        .unwrap();
    let sheet = workbook.add_worksheet();
    sheet.set_name("导入表").unwrap();
    for (column, name) in COLUMNS.iter().enumerate() {
        sheet.write_string(0, column as u16, *name).unwrap();
    }
    for row in 1..=1000 {
        sheet.write_number(row, 8, 0).unwrap();
    }
    let csv = convert_workbook(&mut workbook);
    assert_eq!(records(&csv).len(), 1000);
}

#[test]
fn rejects_formula_even_with_cached_value_and_reports_cell() {
    let mut workbook = workbook();
    workbook
        .worksheet_from_index(0)
        .unwrap()
        .write_formula(2, 4, Formula::new("=1+1"))
        .unwrap();
    let error = convert(&workbook.save_to_buffer().unwrap()).unwrap_err();
    assert!(error.1.message.contains("第 3 行第 5 列（返利比例（%））"));
    assert!(error.1.message.contains("公式"));
}

#[test]
fn rejects_bad_headers_extra_columns_rows_and_newlines() {
    for (row, column, value, reason) in [
        (0, 1, "改名", "列名"),
        (1, 27, "额外", "27列"),
        (1001, 8, "0", "1000"),
        (1, 0, "虚构\n客户", "换行"),
    ] {
        let mut workbook = workbook();
        workbook
            .worksheet_from_index(0)
            .unwrap()
            .write_string(row, column, value)
            .unwrap();
        let error = convert(&workbook.save_to_buffer().unwrap()).unwrap_err();
        assert!(error.1.message.contains(reason), "{}", error.1.message);
    }
}

#[test]
fn rejects_missing_sheet_merge_invalid_files_and_oversized_csv() {
    assert!(convert(b"not xlsx").is_err());
    assert!(
        convert(&vec![0; MAX_XLSX_BYTES + 1])
            .unwrap_err()
            .1
            .message
            .contains("2 MiB")
    );
    let mut workbook = workbook();
    workbook
        .worksheet_from_index(0)
        .unwrap()
        .set_name("非导入表")
        .unwrap();
    assert!(
        convert(&workbook.save_to_buffer().unwrap())
            .unwrap_err()
            .1
            .message
            .contains("导入表")
    );
    workbook
        .worksheet_from_index(0)
        .unwrap()
        .set_name("导入表")
        .unwrap()
        .merge_range(1, 0, 1, 1, "合并", &Format::new())
        .unwrap();
    assert!(
        convert(&workbook.save_to_buffer().unwrap())
            .unwrap_err()
            .1
            .message
            .contains("合并")
    );
    let mut large = super::tests::workbook();
    for row in 1..=100 {
        large
            .worksheet_from_index(0)
            .unwrap()
            .write_string(row, 0, "虚构".repeat(1000))
            .unwrap();
    }
    assert!(
        convert(&large.save_to_buffer().unwrap())
            .unwrap_err()
            .1
            .message
            .contains("512 KiB")
    );
}

#[test]
fn rejects_dtd_duplicate_cells_invalid_types_and_xml_bombs() {
    let bytes = workbook().save_to_buffer().unwrap();
    for replacement in [
        "<!DOCTYPE worksheet [<!ENTITY bad 'bad'>]><worksheet>&bad;</worksheet>",
        "<worksheet><sheetData><row r=\"1\"><c r=\"A1\" t=\"inlineStr\"><is><t>客户名称</t></is></c><c r=\"A1\"/></row></sheetData></worksheet>",
        "<worksheet><sheetData><row r=\"2\"><c r=\"A2\" t=\"e\"><v>#DIV/0!</v></c></row></sheetData></worksheet>",
    ] {
        assert!(convert(&rewrite(&bytes, "xl/worksheets/sheet1.xml", replacement)).is_err());
    }
    let big = "a".repeat(MAX_XML_BYTES as usize + 1);
    assert!(convert(&rewrite(&bytes, "xl/worksheets/sheet1.xml", &big)).is_err());
}

#[test]
fn numeric_formats_do_not_silently_round_or_drop_zeroes() {
    assert_eq!(decimal("2.500E-2", 2).as_deref(), Some("2.5"));
    assert_eq!(decimal("0.000", 0).as_deref(), Some("0"));
    assert_eq!(decimal("1e-2147483648", 0), None);
    assert_eq!(numeric("60", 17, 14, None, false), None);
    assert_eq!(
        numeric("0", 17, 14, None, true).as_deref(),
        Some("1904-01-01")
    );
    assert_eq!(numeric("1234567890123456", 9, 0, None, false), None);
    assert_eq!(numeric("12", 9, 164, Some("000-000"), false), None);
    assert_eq!(numeric("12", 9, 164, Some(r"000\-000"), false), None);
    assert_eq!(numeric("12", 9, 164, Some("000\"-\"000"), false), None);
}

#[test]
fn preserves_text_percentage_and_csv_quoting_and_rejects_inconsistent_rows() {
    let mut workbook = workbook();
    let sheet = workbook.worksheet_from_index(0).unwrap();
    sheet.write_string(1, 0, "虚构,\"甲\"").unwrap();
    sheet.write_string(1, 4, "2.5%").unwrap();
    let csv = convert_workbook(&mut workbook);
    let rows = records(&csv);
    assert_eq!(&rows[0][0], "虚构,\"甲\"");
    assert_eq!(&rows[0][4], "2.5");
    let bytes = workbook.save_to_buffer().unwrap();
    let inconsistent = "<worksheet><sheetData><row r=\"2\"><c r=\"A3\" t=\"inlineStr\"><is><t>虚构</t></is></c></row></sheetData></worksheet>";
    assert!(
        convert(&rewrite(&bytes, "xl/worksheets/sheet1.xml", inconsistent))
            .unwrap_err()
            .1
            .message
            .contains("所在行不一致")
    );
}

#[test]
fn reads_iso_dates_and_bounds_repeated_shared_string_expansion() {
    let bytes = workbook().save_to_buffer().unwrap();
    let mut archive = zip::ZipArchive::new(Cursor::new(bytes.as_slice())).unwrap();
    let header = xml(&mut archive, "xl/worksheets/sheet1.xml").unwrap();
    let iso = header.replace(
        "</sheetData>",
        "<row r=\"3\"><c r=\"R3\" t=\"d\"><v>2026-12-13T00:00:00Z</v></c></row></sheetData>",
    );
    let csv = convert(&rewrite(&bytes, "xl/worksheets/sheet1.xml", &iso)).unwrap();
    assert_eq!(&records(&csv)[1][17], "2026-12-13");
    let mut workbook = workbook();
    for row in 1..=1000 {
        workbook
            .worksheet_from_index(0)
            .unwrap()
            .write_string(row, 0, "虚构".repeat(1000))
            .unwrap();
    }
    assert!(
        convert(&workbook.save_to_buffer().unwrap())
            .unwrap_err()
            .1
            .message
            .contains("512 KiB")
    );
}

#[test]
fn format_sections_follow_value_and_only_active_percent_scales() {
    for code in [
        "0.00;[Red]-0.00%",
        "0.00;[RED]\\-0.00%",
        "0.00;0\";y%\"",
        "0.00;[Red]-0.00%;0;@",
    ] {
        assert_eq!(
            numeric("0.25", 4, 164, Some(code), false).as_deref(),
            Some("0.25"),
            "{code}"
        );
    }
    for (raw, code, expected) in [
        ("0.25", "0.00%;[Red]-0.00", "25"),
        ("-0.25", "0.00;[Red]-0.00%", "-25"),
        ("0", "0%;0;0.00", "0"),
        ("-0", "0%;0;0.00", "0"),
        ("2.5", "0.00", "2.5"),
        ("0.025", "0.0%", "2.5"),
        ("1.2345", "#,##0.00", "1.2345"),
    ] {
        assert_eq!(
            numeric(raw, 4, 164, Some(code), false).as_deref(),
            Some(expected),
            "{code}"
        );
    }
    for code in [
        "[>=1]0%;0",
        r"0\%",
        "0\"%\"",
        "0%%",
        "0;;",
        "\"incomplete",
        "0;0;0;@;0",
        "0,",
        "# ?/?",
        "0元",
        "yyyy-mm-dd%",
        "0[Unknown]",
    ] {
        let raw = if code == "0;;" { "-1" } else { "0.25" };
        assert_eq!(numeric(raw, 4, 164, Some(code), false), None, "{code}");
    }
    for column in [3, 8, 5, 9, 17] {
        assert_eq!(numeric("0.25", column, 9, None, false), None);
    }
}

#[test]
fn finite_formats_enforce_column_types_dates_and_identifiers() {
    for column in [17, 18, 25, 26] {
        for id in [14, 15, 16, 17, 22] {
            assert_eq!(
                numeric("61", column, id, None, false).as_deref(),
                Some("1900-03-01")
            );
        }
        for code in [
            "yyyy-mm-dd",
            "yyyy/mm/dd",
            "yyyy\"年\"m\"月\"d\"日\"",
            "m/d",
            "mmm-yy",
            r"yyyy\-mm\-dd",
            "yyyy-mm-dd hh:mm:ss",
        ] {
            assert_eq!(
                numeric("61", column, 164, Some(code), false).as_deref(),
                Some("1900-03-01"),
                "{code}"
            );
        }
        assert_eq!(
            numeric("59", column, 14, None, false).as_deref(),
            Some("1900-02-28")
        );
        assert_eq!(
            numeric("2958465", column, 14, None, false).as_deref(),
            Some("9999-12-31")
        );
        assert_eq!(
            numeric("2957003", column, 14, None, true).as_deref(),
            Some("9999-12-31")
        );
        for raw in ["0", "60", "2958466", "61.5"] {
            assert_eq!(numeric(raw, column, 14, None, false), None, "{raw}");
        }
        assert_eq!(numeric("2957004", column, 14, None, true), None);
        assert_eq!(numeric("61", column, 0, None, false), None);
    }
    for column in [3, 4, 5, 8, 16, 17] {
        for id in [18, 19, 20, 21, 32, 33, 45, 46, 47] {
            for raw in ["0.5", "1"] {
                assert_eq!(numeric(raw, column, id, None, false), None, "{id} {column}");
            }
        }
        for code in ["h:mm", "mm:ss", "[h]:mm", "h:mm AM/PM", "[m]", "[s]"] {
            assert_eq!(numeric("1", column, 164, Some(code), false), None, "{code}");
        }
    }
    for column in [9, 10, 12] {
        for (raw, code, expected) in [
            ("12", "00000", "00012"),
            ("0", "000", "000"),
            ("123456789012345", "General", "123456789012345"),
        ] {
            assert_eq!(
                numeric(raw, column, 164, Some(code), false).as_deref(),
                Some(expected)
            );
        }
        for raw in ["-1", "1.2", "1234567890123456"] {
            assert_eq!(numeric(raw, column, 0, None, false), None);
        }
        assert_eq!(
            numeric("1", column, 164, Some(&"0".repeat(101)), false),
            None
        );
    }
    for column in [0, 1, 2, 7, 11, 13, 14, 15, 19, 20, 21, 22] {
        assert_eq!(numeric("12", column, 0, None, false), None);
    }
    for column in [5, 6, 23] {
        assert_eq!(
            numeric("12", column, 49, None, false).as_deref(),
            Some("12")
        );
        assert_eq!(numeric("1.5", column, 0, None, false), None);
    }
    for column in [16, 24] {
        for raw in ["0", "1"] {
            assert_eq!(numeric(raw, column, 0, None, false).as_deref(), Some(raw));
        }
        assert_eq!(numeric("2", column, 0, None, false), None);
    }
    assert_eq!(numeric("0.5", 8, 0, None, false).as_deref(), Some("0.5"));
    assert_eq!(numeric("1", 8, 999, None, false), None);
    assert_eq!(numeric("1", 8, 14, None, false), None);
    assert_eq!(numeric("0.025", 4, 10, None, false).as_deref(), Some("2.5"));
}

fn styles_fixture(
    styles: &str,
    sheet_prefix: &str,
    row_attributes: &str,
    cell_attributes: &str,
) -> Vec<u8> {
    let bytes = workbook().save_to_buffer().unwrap();
    let mut archive = zip::ZipArchive::new(Cursor::new(bytes.as_slice())).unwrap();
    let sheet = xml(&mut archive, "xl/worksheets/sheet1.xml").unwrap();
    let sheet = sheet.replace("<sheetData>",&format!("{sheet_prefix}<sheetData>")).replace("</sheetData>",&format!("<row r=\"7\" {row_attributes}><c r=\"E7\" {cell_attributes}><v>0.25</v></c></row></sheetData>"));
    rewrite(
        &rewrite(&bytes, "xl/styles.xml", styles),
        "xl/worksheets/sheet1.xml",
        &sheet,
    )
}

#[test]
fn effective_styles_respect_cell_row_column_defaults_and_parent_flags() {
    let styles = "<styleSheet><numFmts><numFmt numFmtId=\"164\" formatCode=\"General\"/><numFmt numFmtId=\"165\" formatCode=\"@\"/></numFmts><cellStyleXfs><xf numFmtId=\"9\"/></cellStyleXfs><cellXfs><xf numFmtId=\"164\"/><xf numFmtId=\"9\"/><xf numFmtId=\"165\"/><xf numFmtId=\"0\" applyNumberFormat=\"false\" xfId=\"0\"/></cellXfs><dxfs><dxf><numFmt numFmtId=\"164\" formatCode=\"0%\"/></dxf></dxfs></styleSheet>";
    for (cols, row, cell, expected) in [
        ("", "", "", "0.25"),
        (
            "<cols><col min=\"5\" max=\"5\" style=\"1\"/></cols>",
            "",
            "",
            "25",
        ),
        (
            "<cols><col min=\"5\" max=\"5\" style=\"1\"/></cols>",
            "s=\"2\" customFormat=\"1\"",
            "",
            "0.25",
        ),
        (
            "<cols><col min=\"5\" max=\"5\" style=\"1\"/></cols>",
            "s=\"1\" customFormat=\"1\"",
            "s=\"0\"",
            "0.25",
        ),
        ("", "", "s=\"3\"", "25"),
    ] {
        let csv = convert(&styles_fixture(styles, cols, row, cell)).unwrap();
        assert_eq!(&records(&csv)[5][4], expected);
    }
    for (style, cols, row, cell) in [
        (styles, "", "", "s=\"99\""),
        (
            "<styleSheet><cellXfs><xf numFmtId=\"0\"/></cellXfs><cellXfs><xf numFmtId=\"9\"/></cellXfs></styleSheet>",
            "",
            "",
            "",
        ),
        (
            "<styleSheet><cellXfs><xf numFmtId=\"0\" applyNumberFormat=\"0\" xfId=\"99\"/></cellXfs></styleSheet>",
            "",
            "",
            "",
        ),
        (
            styles,
            "<cols><col min=\"5\" max=\"5\" style=\"0\"/><col min=\"5\" max=\"6\" style=\"1\"/></cols>",
            "",
            "",
        ),
        (styles, "", "customFormat=\"1\"", ""),
        (
            "<styleSheet><cellXfs><xf numFmtId=\"164\"/></cellXfs></styleSheet>",
            "",
            "",
            "",
        ),
        (
            "<styleSheet><numFmts><numFmt numFmtId=\"164\" formatCode=\"0\"/><numFmt numFmtId=\"164\" formatCode=\"0%\"/></numFmts><cellXfs><xf numFmtId=\"164\"/></cellXfs></styleSheet>",
            "",
            "",
            "",
        ),
    ] {
        let error = convert(&styles_fixture(style, cols, row, cell)).unwrap_err();
        assert!(
            error.1.message.contains("第 7 行第 5 列（返利比例（%））"),
            "{}",
            error.1.message
        );
    }
}
