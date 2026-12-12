use serde_json::Value;
use std::{
    env,
    ffi::OsString,
    fs::{self, File},
    io::{self, BufRead, BufReader, Write},
    path::{Path, PathBuf},
    process::{Command, Stdio},
};
use zip::{CompressionMethod, ZipWriter, write::SimpleFileOptions};

type Result<T> = std::result::Result<T, Box<dyn std::error::Error>>;

const USAGE: &str = "用法：\n  cargo xtask run [--release] [启动参数]\n  cargo xtask build [--output 目录]\n\n加 --release 构建并运行发布版本，用于服务器部署；不加则运行调试版本。\n运行参数见 cargo xtask run --help。打包默认写入 dist/。";

fn main() {
    if let Err(error) = execute() {
        eprintln!("{error}");
        std::process::exit(1);
    }
}

fn execute() -> Result<()> {
    let root = Path::new(env!("CARGO_MANIFEST_DIR")).parent().unwrap();
    let mut args = env::args_os().skip(1);
    match args.next().as_deref().and_then(|arg| arg.to_str()) {
        None | Some("-h" | "--help") => println!("{USAGE}"),
        Some("run") => run(root, args.collect())?,
        Some("build") => {
            let output = match args.next().as_deref().and_then(|arg| arg.to_str()) {
                None => root.join("dist"),
                Some("-h" | "--help") => {
                    println!(
                        "用法：cargo xtask build [--output 目录]\n生成当前系统和架构的 ZIP 发布包。"
                    );
                    return Ok(());
                }
                Some("--output") => PathBuf::from(args.next().ok_or("--output 需要一个目录")?),
                Some(option) => return Err(format!("未知打包参数：{option}").into()),
            };
            if args.next().is_some() {
                return Err("打包仅接受 --output 目录".into());
            }
            build(root, &output)?;
        }
        Some(action) => return Err(format!("未知指令：{action}\n{USAGE}").into()),
    }
    Ok(())
}

fn checked(command: &mut Command, stage: &str) -> Result<()> {
    let status = command
        .status()
        .map_err(|error| format!("{stage}失败：{error}"))?;
    if !status.success() {
        return Err(format!("{stage}失败（{status}）").into());
    }
    Ok(())
}

fn cargo(root: &Path) -> Command {
    let mut command = Command::new(env!("CARGO"));
    command.current_dir(root);
    command
}

fn run(root: &Path, args: Vec<OsString>) -> Result<()> {
    let help = args.iter().any(|arg| arg == "--help" || arg == "-h");
    let release = args.iter().any(|arg| arg == "--release");
    let args: Vec<OsString> = args.into_iter().filter(|arg| arg != "--release").collect();
    if !help {
        frontend(root)?;
    }
    let mut command = cargo(root);
    command.args([
        "run",
        "--quiet",
        "--locked",
        "--package",
        "sales-ordering",
        "--bin",
        "sales-ordering",
    ]);
    if release {
        command.arg("--release");
    }
    command.arg("--");
    if env::var_os("SALES_CATALOG").is_none() && !args.iter().any(|arg| arg == "--mode") {
        command.args(["--mode", "demo"]);
    }
    command.args(args);
    checked(&mut command, "运行销售开单")
}

fn frontend(root: &Path) -> Result<()> {
    let web = root.join("web");
    if !web.join("node_modules/esbuild/package.json").is_file()
        || !web.join("node_modules/react/package.json").is_file()
        || !web.join("node_modules/react-dom/package.json").is_file()
    {
        install_frontend(&web)?;
    }
    checked(
        Command::new("node").arg("build.mjs").current_dir(&web),
        "构建前端",
    )?;
    checked(
        Command::new("node")
            .arg(root.join("scripts/check-manual-package.mjs"))
            .arg(root),
        "检查受控手册产物",
    )
}

#[cfg(not(windows))]
fn install_frontend(web: &Path) -> Result<()> {
    checked(
        Command::new("npm").arg("ci").current_dir(web),
        "安装前端依赖",
    )
}

#[cfg(windows)]
fn install_frontend(web: &Path) -> Result<()> {
    // Node installers put npm beside node.exe. Look on PATH as well for separate npm installs.
    let find_npm = r#"
const { existsSync } = require('node:fs');
const { delimiter, dirname, join } = require('node:path');
const paths = [dirname(process.execPath), ...(process.env.PATH || '').split(delimiter)];
const cli = paths.filter(Boolean).map(dir => join(dir, 'node_modules/npm/bin/npm-cli.js')).find(existsSync);
if (!cli) throw new Error('请先安装随 Node.js 分发的 npm');
process.argv.splice(1, 0, cli, 'ci');
require(cli);
"#;
    checked(
        Command::new("node").args(["-e", find_npm]).current_dir(web),
        "安装前端依赖",
    )
}

fn release_binary(root: &Path) -> Result<PathBuf> {
    let mut process = cargo(root)
        .args([
            "build",
            "--locked",
            "--release",
            "--package",
            "sales-ordering",
            "--bin",
            "sales-ordering",
            "--message-format=json-render-diagnostics",
        ])
        .stdout(Stdio::piped())
        .spawn()?;
    let mut executable = None;
    let output = process.stdout.take().expect("Cargo stdout");
    for line in BufReader::new(output).lines() {
        let line = line?;
        if let Ok(message) = serde_json::from_str::<Value>(&line) {
            if message["reason"] == "compiler-artifact"
                && message["target"]["name"] == "sales-ordering"
            {
                executable = message["executable"].as_str().map(PathBuf::from);
            }
        } else {
            eprintln!("{line}");
        }
    }
    if !process.wait()?.success() {
        return Err("构建销售开单失败".into());
    }
    executable.ok_or_else(|| "Cargo 未返回发布程序的路径".into())
}

/// 前端产物名带内容哈希（main.<hash>.js/css），打包时按目录枚举，
/// 不能写死 main.js/main.css，否则发布包会缺静态资源。
fn web_assets(root: &Path) -> Result<Vec<String>> {
    let dist = root.join("web/dist");
    let mut files = Vec::new();
    for entry in fs::read_dir(&dist)? {
        let entry = entry?;
        if !entry.file_type()?.is_file() {
            continue;
        }
        let file_name = entry
            .file_name()
            .into_string()
            .map_err(|_| "前端产物文件名不是合法 UTF-8")?;
        files.push(format!("web/dist/{file_name}"));
    }
    if !files.iter().any(|path| path.ends_with("/index.html")) {
        return Err("前端产物缺少 index.html，请先构建前端".into());
    }
    private_assets(root, &root.join("web/private/manual"), &mut files)?;
    files.sort();
    files.push("catalog-fields.json".into());
    Ok(files)
}

fn private_assets(root: &Path, directory: &Path, files: &mut Vec<String>) -> Result<()> {
    for entry in fs::read_dir(directory)? {
        let entry = entry?;
        if !entry.file_type()?.is_file() {
            return Err("手册产物不得含符号链接或子目录".into());
        }
        files.push(
            entry
                .path()
                .strip_prefix(root)?
                .to_str()
                .ok_or("手册产物路径不是 UTF-8")?
                .replace('\\', "/"),
        );
    }
    if !["authz.json", "topics.json", "assets.json"]
        .iter()
        .all(|name| directory.join(name).is_file())
    {
        return Err("缺少手册私有索引".into());
    }
    Ok(())
}

fn build(root: &Path, output: &Path) -> Result<()> {
    frontend(root)?;
    let executable = release_binary(root)?;
    let platform = format!("{}-{}", env::consts::OS, env::consts::ARCH);
    let name = format!("sales-ordering-{platform}");
    fs::create_dir_all(output)?;
    let archive_path = output.join(format!("{name}.zip"));
    let temporary = output.join(format!(".{name}-{}.tmp", std::process::id()));
    let result = (|| -> Result<()> {
        let mut zip = ZipWriter::new(File::create(&temporary)?);
        let options = SimpleFileOptions::default().compression_method(CompressionMethod::Deflated);
        let exe_name = format!("sales-ordering{}", env::consts::EXE_SUFFIX);
        zip.start_file(
            format!("{name}/{exe_name}"),
            options.unix_permissions(0o755),
        )?;
        io::copy(&mut File::open(executable)?, &mut zip)?;
        for path in web_assets(root)? {
            zip.start_file(format!("{name}/{path}"), options)?;
            io::copy(&mut File::open(root.join(&path))?, &mut zip)?;
        }
        zip.start_file(format!("{name}/README.md"), options)?;
        zip.write_all(include_bytes!("package-readme.md"))?;
        zip.finish()?;
        fs::rename(&temporary, &archive_path)?;
        Ok(())
    })();
    if result.is_err() {
        let _ = fs::remove_file(&temporary);
    }
    result?;
    println!("发布包：{}", std::path::absolute(archive_path)?.display());
    Ok(())
}
