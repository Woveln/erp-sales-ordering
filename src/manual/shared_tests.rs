use super::*;
use serde_json::json;

#[test]
fn repeated_percent_decoding_reaches_fixpoint_for_every_manual_alias_vector() {
    for path in [
        "/%6danual/topics.json",
        "/%6DANUAL/topics.json",
        "/%256danual/topics.json",
        "/%256danual%2ftopics.json",
        "/%256danual/%74opics.json",
        "/%256danual/topics%2ejson",
        "/%25256danual/topics.json",
        "/%25252fmanual/topics.json",
        "/%252f%252fmanual/topics.json",
        "/%6danual%5ctopics.json",
        "/%256danual%255ctopics.json",
        "/%252525252525256danual/topics.json",
        "//manual/topics.json",
        "/./manual/topics.json",
    ] {
        assert!(static_manual_alias(path), "{path}");
    }
    for path in [
        "/manual/topics.json",
        "/",
        "/index.html",
        "/main.0123456789ab.js",
        "/favicon.ico",
        "/api/manual",
        "/manualish/topics.json",
    ] {
        assert!(!static_manual_alias(path), "{path}");
    }
}

#[test]
fn malformed_percent_or_non_utf8_paths_fail_closed_without_panic() {
    for path in [
        "/%zzmanual/topics.json",
        "/%6manual/topics.json",
        "/%ffmanual/topics.json",
        "/%25ffmanual/topics.json",
    ] {
        assert!(!static_manual_alias(path), "{path}");
        assert!(decode_path_to_fixpoint(path).is_none(), "{path}");
    }
}

#[tokio::test]
async fn frozen_image_cases_keep_text_but_deny_get_and_head_when_independent_gate_fails() {
    use axum::{Router, body::Body, http::Request};
    use tower::ServiceExt;
    let table: Value = serde_json::from_str(include_str!("../../web/manual-authz.json")).unwrap();
    for case in table["sharedImageCases"].as_array().unwrap() {
        let name = case["name"].as_str().unwrap();
        let identity = &case["identity"];
        let topic_id = case["topicId"].as_str().unwrap();
        let stem = case["stem"].as_str().unwrap();
        // 合成正文夹具让 cargo test 不依赖前端构建产物；真实文件另在离线包逐图核验。
        let authz: Authorization = serde_json::from_value(table.clone()).unwrap();
        let rule = authz
            .topics
            .iter()
            .find(|rule| rule.id == topic_id)
            .unwrap();
        let variants = rule.variants.iter().map(|key| {
            let mut step = json!({"key":case["stepKey"],"title":"步骤","text":"保留的权限说明",
                "image":{"stem":stem,"alt":"受控图注","width":1440,"height":900,"gate":table["shotGates"][stem]}});
            if topic_id == "prices" && case["stepKey"] == "sync" { step["gate"] = json!("admin-price-sync"); }
            json!({"key":key,"title":"专题","intro":"说明","steps":[step]})
        }).collect::<Vec<_>>();
        let document = serde_json::from_value(
            json!({"version":1,"topics":[{"id":topic_id,"variants":variants}]}),
        )
        .unwrap();
        let url = format!("/manual/{stem}.0123456789ab.png");
        let library = Arc::new(Library {
            authz,
            document,
            assets: BTreeMap::from([(
                stem.to_owned(),
                Asset {
                    url,
                    bytes: Bytes::from_static(b"private-image"),
                },
            )]),
        });
        let visible = library.visible(identity);
        let step = visible
            .topics
            .iter()
            .find(|topic| topic.id == topic_id)
            .and_then(|topic| topic.steps.iter().find(|step| step.key == case["stepKey"]));
        assert_eq!(
            step.is_some(),
            case["stepVisible"].as_bool().unwrap(),
            "step: {name}"
        );
        let image = step.and_then(|step| step.image);
        let allowed = case["imageVisible"].as_bool().unwrap();
        assert_eq!(
            image.is_some_and(|image| image.stem == stem),
            allowed,
            "image/alt: {name}"
        );
        assert_eq!(visible.images.contains_key(stem), allowed, "map: {name}");
        let url = library.assets[stem].url.clone();
        let route_library = library.clone();
        let route_identity = identity.clone();
        let router = Router::new().route(
            "/manual/{filename}",
            axum::routing::get(move |Path(filename): Path<String>| {
                let library = route_library.clone();
                let identity = route_identity.clone();
                async move { image_response(&library, &identity, &filename) }
            }),
        );
        for method in ["GET", "HEAD"] {
            let response = router
                .clone()
                .oneshot(
                    Request::builder()
                        .method(method)
                        .uri(&url)
                        .header(header::IF_NONE_MATCH, "*")
                        .header(header::RANGE, "bytes=0-3")
                        .body(Body::empty())
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(
                response.status(),
                if allowed {
                    StatusCode::OK
                } else {
                    StatusCode::FORBIDDEN
                },
                "{method} {name}"
            );
        }
    }
}

#[test]
fn rust_authorizer_matches_every_frozen_cross_client_identity_case() {
    let table: Value = serde_json::from_str(include_str!("../../web/manual-authz.json")).unwrap();
    let authz: Authorization = serde_json::from_value(table.clone()).unwrap();
    // 补齐合成专题只为核对完整目录；正文/图与真实接口在其它测试和离线包烟测核验。
    let topics = authz.topics.iter().map(|rule| {
        let variants = rule.variants.iter().map(|key| {
            let steps = if rule.id == "gift-split" {
                let keys: &[&str] = match key.as_str() {
                    "rules" => &["entry","config","saved","order","detail"],
                    "sales" => &["order","detail"],
                    _ => &["detail"],
                };
                keys.iter().map(|key| json!({"key":key,"title":"步骤","text":"说明",
                    "gate":match *key { "entry" | "config" | "saved" => "manage-rules", "order" => "open-order", _ => "internal" }})).collect()
            } else { vec![json!({"key":"read","title":"阅读","text":"说明"})] };
            json!({"key":key,"title":"专题","intro":"说明","steps":steps})
        }).collect::<Vec<_>>();
        json!({"id":rule.id,"variants":variants})
    }).collect::<Vec<_>>();
    let document = serde_json::from_value(json!({"version":1,"topics":topics})).unwrap();
    let library = Library {
        authz,
        document,
        assets: BTreeMap::new(),
    };
    library.validate().unwrap();
    let cases = table["sharedCases"].as_array().unwrap();
    assert!(cases.len() >= 27);
    for case in cases {
        let name = case["name"].as_str().unwrap();
        let identity = &case["identity"];
        let allowed: BTreeSet<_> = library
            .authz
            .gates
            .keys()
            .filter(|gate| library.gate(gate, identity, 0))
            .cloned()
            .collect();
        let expected: BTreeSet<String> = serde_json::from_value(case["gates"].clone()).unwrap();
        assert_eq!(allowed, expected, "gate set: {name}");
        let navigation = library.authz.navigation.iter().filter(|page| page.visible.allows(identity)).map(|page|
            json!({"key":page.key,"tabs":page.tabs.iter().filter(|tab| tab.visible.allows(identity)).map(|tab| &tab.key).collect::<Vec<_>>()})).collect::<Vec<_>>();
        assert_eq!(json!(navigation), case["navigation"], "navigation: {name}");
        let visible = library.visible(identity);
        assert_eq!(
            json!(
                visible
                    .topics
                    .iter()
                    .map(|topic| topic.id)
                    .collect::<Vec<_>>()
            ),
            case["topicIds"],
            "topics: {name}"
        );
        let split = visible.topics.iter().find(|topic| topic.id == "gift-split").map(|topic|
            json!({"page":topic.page,"key":topic.key,"stepKeys":topic.steps.iter().map(|step| step.key).collect::<Vec<_>>()}));
        assert_eq!(
            split.unwrap_or(Value::Null),
            case["giftSplit"],
            "gift split: {name}"
        );
    }
}
