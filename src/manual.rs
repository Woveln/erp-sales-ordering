//! 手册正文与原图只从静态根外的私有产物读取；每次请求按现有会话重新授权。

use super::{AppState, Identity};
use axum::{
    Extension, Json,
    body::{Body, Bytes},
    extract::{Path, State},
    http::{HeaderValue, StatusCode, header},
    response::{IntoResponse, Response},
};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::{
    collections::{BTreeMap, BTreeSet},
    fs,
    path::{Path as FsPath, PathBuf},
    sync::Arc,
};

type LoadResult<T> = std::result::Result<T, Box<dyn std::error::Error>>;

#[derive(Clone, Default)]
pub(super) struct Manuals(Option<Arc<Library>>);

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct Condition {
    audience: Option<String>,
    #[serde(default)]
    capabilities: BTreeMap<String, bool>,
    #[serde(default, deserialize_with = "nonempty_refs")]
    role_in: Vec<String>,
    page: Option<String>,
    #[serde(default)]
    tabs: Vec<String>,
    #[serde(default, deserialize_with = "nonempty_refs")]
    all: Vec<String>,
    #[serde(default, deserialize_with = "nonempty_refs")]
    any: Vec<String>,
    #[serde(default, deserialize_with = "nonempty_refs")]
    not: Vec<String>,
}

#[derive(Deserialize)]
struct Authorization {
    version: u32,
    gates: BTreeMap<String, Condition>,
    topics: Vec<TopicRule>,
    navigation: Vec<Navigation>,
    #[serde(rename = "shotGates")]
    shot_gates: BTreeMap<String, String>,
    #[serde(default, rename = "shotHeights")]
    shot_heights: BTreeMap<String, u32>,
}

fn nonempty_refs<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> std::result::Result<Vec<String>, D::Error> {
    let values = Vec::<String>::deserialize(deserializer)?;
    if values.is_empty() {
        return Err(serde::de::Error::custom("授权引用数组不能为空"));
    }
    Ok(values)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct TopicRule {
    id: String,
    audience: String,
    gate: String,
    page: String,
    #[serde(default)]
    tabs: Vec<String>,
    variants: Vec<String>,
}

#[derive(Deserialize)]
struct Navigation {
    key: String,
    visible: NavigationCondition,
    #[serde(default)]
    tabs: Vec<NavigationTab>,
}

#[derive(Deserialize)]
struct NavigationTab {
    key: String,
    visible: NavigationCondition,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct NavigationCondition {
    always: Option<bool>,
    all_capabilities: Option<Vec<String>>,
    any_capabilities: Option<Vec<String>>,
}

impl NavigationCondition {
    fn allows(&self, identity: &Value) -> bool {
        self.always == Some(true)
            || self
                .all_capabilities
                .as_ref()
                .is_some_and(|keys| keys.iter().all(|key| js_truthy(&identity[key])))
            || self
                .any_capabilities
                .as_ref()
                .is_some_and(|keys| keys.iter().any(|key| js_truthy(&identity[key])))
    }

    fn valid(&self) -> bool {
        let fields = usize::from(self.always.is_some())
            + usize::from(self.all_capabilities.is_some())
            + usize::from(self.any_capabilities.is_some());
        fields == 1
            && self.always.is_none_or(|value| value)
            && self
                .all_capabilities
                .iter()
                .chain(&self.any_capabilities)
                .all(|keys| {
                    !keys.is_empty()
                        && keys
                            .iter()
                            .all(|key| key == "staff" || key.starts_with("can_"))
                })
    }
}

fn js_truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(value) => *value,
        Value::Number(value) => value.as_f64().is_some_and(|value| value != 0.0),
        Value::String(value) => !value.is_empty(),
        Value::Array(_) | Value::Object(_) => true,
    }
}

#[derive(Deserialize)]
struct Document {
    version: u32,
    topics: Vec<Topic>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Topic {
    id: String,
    variants: Vec<Variant>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Variant {
    key: String,
    title: String,
    intro: String,
    steps: Vec<Step>,
    tips: Option<Vec<Tip>>,
    contact: Option<String>,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Step {
    key: String,
    title: String,
    text: String,
    #[serde(skip_serializing)]
    gate: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    image: Option<Image>,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Tip {
    title: String,
    text: String,
    #[serde(skip_serializing)]
    gate: Option<String>,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Image {
    stem: String,
    alt: String,
    width: u32,
    height: u32,
    #[serde(skip_serializing)]
    gate: Option<String>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct AssetIndex {
    version: u32,
    images: BTreeMap<String, String>,
}

struct Asset {
    url: String,
    bytes: Bytes,
}

struct Library {
    authz: Authorization,
    document: Document,
    assets: BTreeMap<String, Asset>,
}

#[derive(Serialize)]
struct VisibleTopic<'a> {
    id: &'a str,
    page: &'a str,
    key: &'a str,
    title: &'a str,
    intro: &'a str,
    steps: Vec<VisibleStep<'a>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    tips: Option<Vec<&'a Tip>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    contact: Option<&'a str>,
}

#[derive(Serialize)]
struct VisibleStep<'a> {
    key: &'a str,
    title: &'a str,
    text: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    image: Option<&'a Image>,
}

#[derive(Serialize)]
struct VisibleManual<'a> {
    version: u32,
    topics: Vec<VisibleTopic<'a>>,
    images: BTreeMap<&'a str, &'a str>,
}

impl Manuals {
    pub(super) fn for_web(web: &FsPath) -> Self {
        let root = std::env::var_os("SALES_MANUAL_ROOT")
            .map(PathBuf::from)
            .unwrap_or_else(|| {
                web.parent()
                    .unwrap_or_else(|| FsPath::new("."))
                    .join("private")
            });
        match Library::load(&root, web) {
            Ok(library) => Self(Some(Arc::new(library))),
            Err(error) => {
                eprintln!("使用手册已关闭（私有产物缺失或无效）：{error}；开单服务不受影响");
                Self::default()
            }
        }
    }
}

fn json_file<T: serde::de::DeserializeOwned>(path: &FsPath) -> LoadResult<T> {
    if !fs::symlink_metadata(path)?.file_type().is_file() {
        return Err("手册产物必须是普通文件".into());
    }
    Ok(serde_json::from_slice(&fs::read(path)?)?)
}

impl Library {
    fn load(root: &FsPath, web: &FsPath) -> LoadResult<Self> {
        let root = root.canonicalize()?;
        let web = web.canonicalize()?;
        if root.starts_with(&web) {
            return Err("手册私有目录不得位于前端静态根内".into());
        }
        let directory = root.join("manual");
        if fs::symlink_metadata(&directory)?.file_type().is_symlink() {
            return Err("手册目录不得为符号链接".into());
        }
        let authz: Authorization = json_file(&directory.join("authz.json"))?;
        let document: Document = json_file(&directory.join("topics.json"))?;
        let index: AssetIndex = json_file(&directory.join("assets.json"))?;
        if authz.version != 1 || document.version != authz.version || index.version != authz.version
        {
            return Err("手册产物版本不一致或不受支持".into());
        }
        let mut library = Self {
            authz,
            document,
            assets: BTreeMap::new(),
        };
        library.validate()?;
        let mut files = BTreeSet::from([
            "authz.json".to_owned(),
            "topics.json".to_owned(),
            "assets.json".to_owned(),
        ]);
        for (stem, url) in index.images {
            if !valid_stem(&stem) {
                return Err("手册资源 stem 无效".into());
            }
            let filename = url.strip_prefix("/manual/").ok_or("手册资源 URL 无效")?;
            let hash = filename
                .strip_prefix(&format!("{stem}."))
                .and_then(|name| name.strip_suffix(".png"))
                .ok_or("手册资源名无效")?;
            if hash.len() != 12
                || !hash
                    .bytes()
                    .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
            {
                return Err("手册资源哈希无效".into());
            }
            let path = directory.join(filename);
            if !fs::symlink_metadata(&path)?.file_type().is_file() {
                return Err("手册原图必须是普通文件".into());
            }
            let bytes = fs::read(path)?;
            let digest = ring::digest::digest(&ring::digest::SHA256, &bytes);
            let actual: String = digest
                .as_ref()
                .iter()
                .take(6)
                .map(|byte| format!("{byte:02x}"))
                .collect();
            if actual != hash {
                return Err("手册原图哈希不符".into());
            }
            files.insert(filename.to_owned());
            library.assets.insert(
                stem,
                Asset {
                    url,
                    bytes: Bytes::from(bytes),
                },
            );
        }
        let mut used = BTreeSet::new();
        for topic in &library.document.topics {
            for variant in &topic.variants {
                for image in variant.steps.iter().filter_map(|step| step.image.as_ref()) {
                    let asset = library.assets.get(&image.stem).ok_or("缺少手册原图")?;
                    let bytes = &asset.bytes;
                    if bytes.len() < 24
                        || &bytes[..8] != b"\x89PNG\r\n\x1a\n"
                        || &bytes[12..16] != b"IHDR"
                        || bytes[16..20] != image.width.to_be_bytes()
                        || bytes[20..24] != image.height.to_be_bytes()
                    {
                        return Err("手册原图格式或尺寸不符".into());
                    }
                    used.insert(image.stem.as_str());
                }
            }
        }
        if used.len() != library.assets.len() {
            return Err("存在未引用的手册原图".into());
        }
        for entry in fs::read_dir(directory)? {
            let entry = entry?;
            if !entry.file_type()?.is_file()
                || !files.remove(&entry.file_name().to_string_lossy().to_string())
            {
                return Err("手册私有目录存在多余或非法文件".into());
            }
        }
        if !files.is_empty() {
            return Err("手册产物不完整".into());
        }
        Ok(library)
    }

    fn validate(&self) -> LoadResult<()> {
        let authz = &self.authz;
        if authz.gates.is_empty() || authz.navigation.is_empty() || self.document.topics.is_empty()
        {
            return Err("手册授权声明为空".into());
        }
        let mut pages = BTreeSet::new();
        for navigation in &authz.navigation {
            let mut tabs = BTreeSet::new();
            if !pages.insert(&navigation.key)
                || !navigation.visible.valid()
                || navigation
                    .tabs
                    .iter()
                    .any(|tab| !tabs.insert(&tab.key) || !tab.visible.valid())
            {
                return Err("手册导航授权声明无效".into());
            }
        }
        for condition in authz.gates.values() {
            if condition
                .audience
                .as_deref()
                .is_some_and(|value| !matches!(value, "internal" | "customer"))
                || condition
                    .all
                    .iter()
                    .chain(&condition.any)
                    .chain(&condition.not)
                    .any(|gate| !authz.gates.contains_key(gate))
                || (condition.audience.is_none()
                    && condition.capabilities.is_empty()
                    && condition.role_in.is_empty()
                    && condition.page.is_none()
                    && condition.all.is_empty()
                    && condition.any.is_empty()
                    && condition.not.is_empty())
                || (!condition.tabs.is_empty() && condition.page.is_none())
                || condition.page.as_ref().is_some_and(|key| {
                    !authz.navigation.iter().any(|page| {
                        &page.key == key
                            && condition
                                .tabs
                                .iter()
                                .all(|key| page.tabs.iter().any(|tab| &tab.key == key))
                    })
                })
            {
                return Err("手册授权声明包含未知引用".into());
            }
        }
        fn visit<'a>(
            authz: &'a Authorization,
            gate: &'a str,
            stack: &mut BTreeSet<&'a str>,
            done: &mut BTreeSet<&'a str>,
        ) -> LoadResult<()> {
            if done.contains(gate) {
                return Ok(());
            }
            if !stack.insert(gate) {
                return Err("手册授权声明存在循环".into());
            }
            let condition = authz.gates.get(gate).ok_or("未知授权引用")?;
            for next in condition
                .all
                .iter()
                .chain(&condition.any)
                .chain(&condition.not)
            {
                visit(authz, next, stack, done)?;
            }
            stack.remove(gate);
            done.insert(gate);
            Ok(())
        }
        let mut done = BTreeSet::new();
        for gate in authz.gates.keys() {
            visit(authz, gate, &mut BTreeSet::new(), &mut done)?;
        }
        let mut declarations = BTreeSet::new();
        for rule in &authz.topics {
            if !declarations.insert(&rule.id)
                || !authz.gates.contains_key(&rule.gate)
                || !authz.navigation.iter().any(|page| {
                    page.key == rule.page
                        && rule
                            .tabs
                            .iter()
                            .all(|key| page.tabs.iter().any(|tab| &tab.key == key))
                })
            {
                return Err("手册专题授权引用无效".into());
            }
        }
        let mut ids = BTreeSet::new();
        for topic in &self.document.topics {
            let rule = authz
                .topics
                .iter()
                .find(|rule| rule.id == topic.id)
                .ok_or("未知手册专题")?;
            if !ids.insert(&topic.id)
                || !authz.gates.contains_key(&rule.gate)
                || !matches!(rule.audience.as_str(), "internal" | "customer")
                || topic.variants.len() != rule.variants.len()
            {
                return Err("手册专题声明无效".into());
            }
            let mut variants = BTreeSet::new();
            for variant in &topic.variants {
                if !rule.variants.contains(&variant.key)
                    || !variants.insert(&variant.key)
                    || variant.steps.is_empty()
                    || variant.title.trim().is_empty()
                    || variant.intro.trim().is_empty()
                    || variant
                        .contact
                        .as_ref()
                        .is_some_and(|text| text.trim().is_empty())
                {
                    return Err("手册变体声明无效".into());
                }
                let mut steps = BTreeSet::new();
                for step in &variant.steps {
                    if !steps.insert(&step.key)
                        || !valid_token(&step.key)
                        || step.title.trim().is_empty()
                        || step.text.trim().is_empty()
                        || step
                            .gate
                            .as_ref()
                            .is_some_and(|gate| !authz.gates.contains_key(gate))
                    {
                        return Err("手册步骤声明无效".into());
                    }
                    if let Some(image) = &step.image
                        && (rule.audience == "customer"
                            || !image.stem.starts_with(&format!("{}-", topic.id))
                            || !valid_token(&image.stem)
                            || image.alt.trim().is_empty()
                            || image.width != 1440
                            || image.height
                                != authz.shot_heights.get(&image.stem).copied().unwrap_or(900)
                            || image
                                .gate
                                .as_ref()
                                .is_some_and(|gate| !authz.gates.contains_key(gate))
                            || authz.shot_gates.get(&image.stem).is_some_and(|gate| {
                                image.gate.as_ref().or(step.gate.as_ref()) != Some(gate)
                            }))
                    {
                        return Err("手册镜头授权无效".into());
                    }
                }
                if variant.tips.iter().flatten().any(|tip| {
                    tip.title.trim().is_empty()
                        || tip.text.trim().is_empty()
                        || tip
                            .gate
                            .as_ref()
                            .is_some_and(|gate| !authz.gates.contains_key(gate))
                }) {
                    return Err("手册提示包含未知授权".into());
                }
            }
        }
        Ok(())
    }

    fn visible<'a>(&'a self, identity: &Value) -> VisibleManual<'a> {
        let mut topics = Vec::new();
        let mut images = BTreeMap::new();
        for rule in &self.authz.topics {
            if audience(identity) != rule.audience || !self.gate(&rule.gate, identity, 0) {
                continue;
            }
            let rules = self.gate("manage-rules", identity, 0);
            let open = self.gate("open-order", identity, 0);
            let page = if rule.id == "gift-split" {
                if rules {
                    "policies"
                } else if open {
                    "new"
                } else {
                    "orders"
                }
            } else {
                &rule.page
            };
            if !self.at(page, &rule.tabs, identity, 0) {
                continue;
            }
            let variant_key = if rule.id == "gift-split" {
                if rules {
                    "rules"
                } else if open {
                    "sales"
                } else {
                    "orders"
                }
            } else {
                "default"
            };
            let variant = self
                .document
                .topics
                .iter()
                .find(|topic| topic.id == rule.id)
                .and_then(|topic| {
                    topic
                        .variants
                        .iter()
                        .find(|variant| variant.key == variant_key)
                });
            let Some(variant) = variant else {
                continue;
            };
            let steps: Vec<_> = variant
                .steps
                .iter()
                .filter(|step| {
                    step.gate
                        .as_ref()
                        .is_none_or(|gate| self.gate(gate, identity, 0))
                })
                .map(|step| VisibleStep {
                    key: &step.key,
                    title: &step.title,
                    text: &step.text,
                    image: step.image.as_ref().filter(|image| {
                        image
                            .gate
                            .as_ref()
                            .is_none_or(|gate| self.gate(gate, identity, 0))
                    }),
                })
                .collect();
            if steps.is_empty() {
                continue;
            }
            for image in steps.iter().filter_map(|step| step.image) {
                if let Some(asset) = self.assets.get(&image.stem) {
                    images.insert(image.stem.as_str(), asset.url.as_str());
                }
            }
            topics.push(VisibleTopic {
                id: &rule.id,
                page,
                key: &variant.key,
                title: &variant.title,
                intro: &variant.intro,
                steps,
                tips: variant.tips.as_ref().map(|tips| {
                    tips.iter()
                        .filter(|tip| {
                            tip.gate
                                .as_ref()
                                .is_none_or(|gate| self.gate(gate, identity, 0))
                        })
                        .collect()
                }),
                contact: variant.contact.as_deref(),
            });
        }
        topics.sort_by_key(|topic| {
            self.authz
                .navigation
                .iter()
                .position(|page| page.key == topic.page)
        });
        VisibleManual {
            version: self.document.version,
            topics,
            images,
        }
    }

    fn gate(&self, gate: &str, identity: &Value, depth: usize) -> bool {
        self.authz
            .gates
            .get(gate)
            .is_some_and(|condition| self.allows(condition, identity, depth + 1))
    }

    fn allows(&self, condition: &Condition, identity: &Value, depth: usize) -> bool {
        depth < 64
            && condition
                .audience
                .as_deref()
                .is_none_or(|expected| audience(identity) == expected)
            && condition.capabilities.iter().all(|(key, expected)| {
                identity.get(key).and_then(Value::as_bool) == Some(*expected)
            })
            && (condition.role_in.is_empty()
                || identity["role"]
                    .as_str()
                    .is_some_and(|role| condition.role_in.iter().any(|expected| expected == role)))
            && condition
                .all
                .iter()
                .all(|gate| self.gate(gate, identity, depth + 1))
            && (condition.any.is_empty()
                || condition
                    .any
                    .iter()
                    .any(|gate| self.gate(gate, identity, depth + 1)))
            && condition
                .not
                .iter()
                .all(|gate| !self.gate(gate, identity, depth + 1))
            && condition
                .page
                .as_deref()
                .is_none_or(|page| self.at(page, &condition.tabs, identity, depth + 1))
    }

    fn at(&self, key: &str, tabs: &[String], identity: &Value, depth: usize) -> bool {
        self.authz
            .navigation
            .iter()
            .find(|page| page.key == key)
            .is_some_and(|page| {
                depth < 64
                    && page.visible.allows(identity)
                    && tabs.iter().all(|key| {
                        page.tabs
                            .iter()
                            .find(|tab| &tab.key == key)
                            .is_some_and(|tab| tab.visible.allows(identity))
                    })
            })
    }
}

fn valid_token(token: &str) -> bool {
    token.as_bytes().first().is_some_and(u8::is_ascii_lowercase) && valid_stem(token)
}

fn valid_stem(stem: &str) -> bool {
    !stem.is_empty()
        && stem
            .bytes()
            .all(|byte| byte.is_ascii_lowercase() || byte.is_ascii_digit() || byte == b'-')
}

// ServeDir 和前置路由都可能再次解码；静态守卫必须按最深的解码结果判断。
// 反复按字节解码至不动点（最多 8 轮），任一轮非法百分号/UTF-8 都关闭请求，
// 避免把尚未完全解码的 `manual` 别名交给 ServeDir，也避免 %00/%ff 触发 500。
pub(super) fn static_manual_alias(path: &str) -> bool {
    if path == "/manual" || path.starts_with("/manual/") {
        return false;
    }
    decode_path_to_fixpoint(path).is_some_and(|decoded| {
        decoded
            .split(['/', '\\'])
            .find(|part| !part.is_empty() && *part != ".")
            .is_some_and(|part| {
                part.eq_ignore_ascii_case("manual")
                    || part.trim_matches('\0').eq_ignore_ascii_case("manual")
            })
    })
}

fn decode_path_to_fixpoint(path: &str) -> Option<String> {
    let mut current = path.as_bytes().to_vec();
    for _ in 0..8 {
        let decoded = percent_decode(&current)?;
        if decoded == current {
            return String::from_utf8(decoded).ok();
        }
        current = decoded;
    }
    String::from_utf8(current).ok()
}

fn percent_decode(input: &[u8]) -> Option<Vec<u8>> {
    let mut decoded = Vec::with_capacity(input.len());
    let mut bytes = input.iter().copied();
    while let Some(byte) = bytes.next() {
        if byte != b'%' {
            decoded.push(byte);
            continue;
        }
        let value = bytes.next().and_then(|a| bytes.next().map(|b| [a, b]));
        let hex =
            value.and_then(|value| std::str::from_utf8(&value).ok().map(|hex| hex.to_owned()))?;
        let value = u8::from_str_radix(&hex, 16).ok()?;
        decoded.push(value);
    }
    Some(decoded)
}

pub(super) fn private_headers(response: &mut Response) {
    let headers = response.headers_mut();
    headers.insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static("private, no-store"),
    );
    headers.insert(header::VARY, HeaderValue::from_static("Cookie"));
    headers.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    headers.remove(header::ETAG);
    headers.remove(header::LAST_MODIFIED);
}

fn audience(identity: &Value) -> &'static str {
    let role = identity.get("role").filter(|value| !value.is_null());
    if role.and_then(Value::as_str) == Some("customer")
        || (role.is_none() && identity["staff"] == false)
    {
        "customer"
    } else if identity["staff"] == true
        && (role.is_none()
            || matches!(
                role.and_then(Value::as_str),
                Some("admin" | "staff" | "review_finance")
            ))
    {
        "internal"
    } else {
        "unknown"
    }
}

fn unavailable() -> Response {
    (
        StatusCode::SERVICE_UNAVAILABLE,
        Json(serde_json::json!({"error":"使用手册暂不可用，请联系对应业务员"})),
    )
        .into_response()
}

pub(super) async fn catalog(
    identity: Identity,
    State(state): State<AppState>,
    Extension(manuals): Extension<Manuals>,
) -> Response {
    let Some(library) = manuals.0.as_ref() else {
        return unavailable();
    };
    Json(library.visible(&identity.public(&state.catalog))).into_response()
}

pub(super) async fn image(
    identity: std::result::Result<Identity, super::Error>,
    State(state): State<AppState>,
    Extension(manuals): Extension<Manuals>,
    Path(filename): Path<String>,
) -> Response {
    let Ok(identity) = identity else {
        return StatusCode::FORBIDDEN.into_response();
    };
    let Some(library) = manuals.0.as_ref() else {
        return unavailable();
    };
    image_response(library, &identity.public(&state.catalog), &filename)
}

fn image_response(library: &Library, identity: &Value, filename: &str) -> Response {
    let visible = library.visible(identity);
    let url = format!("/manual/{filename}");
    let asset = visible
        .images
        .iter()
        .find(|(_, allowed)| **allowed == url)
        .and_then(|(stem, _)| library.assets.get(*stem));
    let Some(asset) = asset else {
        return StatusCode::FORBIDDEN.into_response();
    };
    (
        [
            (header::CONTENT_TYPE, "image/png"),
            (header::X_CONTENT_TYPE_OPTIONS, "nosniff"),
        ],
        Body::from(asset.bytes.clone()),
    )
        .into_response()
}

pub(super) async fn deny_image() -> StatusCode {
    StatusCode::FORBIDDEN
}

#[cfg(test)]
mod shared_tests;
#[cfg(test)]
mod tests;
