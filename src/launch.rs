use std::{
    env,
    fs::File,
    io::{self, BufRead, BufReader, IsTerminal, Write},
    net::IpAddr,
    path::PathBuf,
};

type Result<T> = std::result::Result<T, Box<dyn std::error::Error>>;

const HELP: &str = "+原点销售开单

用法：cargo xtask run [启动参数]

  --mode demo|zhibang          档案模式。Cargo 启动默认使用 demo
  --port 端口                  本机端口，默认 3000
  --bind 地址                  监听地址，默认 127.0.0.1。内网 HTTP 直连可用 0.0.0.0
  --data-root 目录             应用数据目录，包含 data/sales.sqlite
  --db-path 路径               指定 SQLite 文件，与 --data-root 二选一
  --web-dist 目录              前端文件目录，默认 web/dist
  --catalog-fields 路径        智邦字段映射 JSON，默认使用包内的原点映射
  --zhibang-url 地址           智邦默认地址，管理员网页保存后优先使用网页设置
  --admin-password-file 路径   从文件首行读取管理员密码，- 表示标准输入
  --insecure-http              HTTP 访问时关闭 Cookie 的 Secure 要求
  -h, --help                   显示帮助

智邦模式在交互终端隐藏输入管理员密码。无人值守可使用密码文件或既有的密码哈希配置。";

#[derive(Default)]
pub(super) struct Options {
    pub mode: Option<String>,
    pub port: Option<u16>,
    pub bind: Option<IpAddr>,
    pub data_root: Option<PathBuf>,
    pub db_path: Option<PathBuf>,
    pub web_dist: Option<PathBuf>,
    pub catalog_fields: Option<PathBuf>,
    pub zhibang_url: Option<String>,
    pub admin_password_file: Option<PathBuf>,
    pub insecure_http: bool,
}

impl Options {
    pub(super) fn parse() -> Result<Option<Self>> {
        let mut options = Self::default();
        let mut args = env::args_os().skip(1);
        while let Some(flag) = args.next() {
            let mut value = || {
                args.next()
                    .ok_or_else(|| format!("参数 {} 缺少值", flag.to_string_lossy()))
            };
            match flag.to_str() {
                Some("-h" | "--help") => {
                    println!("{HELP}");
                    return Ok(None);
                }
                Some("--mode") => {
                    let mode = value()?;
                    match mode.to_str() {
                        Some("demo" | "zhibang") => {
                            options.mode = Some(mode.into_string().unwrap())
                        }
                        _ => return Err("--mode 只接受 demo 或 zhibang".into()),
                    }
                }
                Some("--port") => {
                    options.port = Some(value()?.to_str().ok_or("端口格式无效")?.parse()?);
                }
                Some("--bind") => {
                    let raw = value()?;
                    options.bind = Some(
                        raw.to_str()
                            .ok_or("监听地址格式无效")?
                            .parse()
                            .map_err(|_| "监听地址须为 IP，例如 127.0.0.1 或 0.0.0.0")?,
                    );
                }
                Some("--data-root") => options.data_root = Some(value()?.into()),
                Some("--db-path") => options.db_path = Some(value()?.into()),
                Some("--web-dist") => options.web_dist = Some(value()?.into()),
                Some("--catalog-fields") => options.catalog_fields = Some(value()?.into()),
                Some("--zhibang-url") => {
                    options.zhibang_url =
                        Some(value()?.into_string().map_err(|_| "智邦地址编码无效")?)
                }
                Some("--admin-password-file") => {
                    options.admin_password_file = Some(value()?.into())
                }
                Some("--insecure-http") => options.insecure_http = true,
                _ => {
                    return Err(format!(
                        "未知参数：{}。请运行 cargo xtask run --help",
                        flag.to_string_lossy()
                    )
                    .into());
                }
            }
        }
        if options.data_root.is_some() && options.db_path.is_some() {
            return Err("--data-root 和 --db-path 只能指定一个".into());
        }
        Ok(Some(options))
    }

    pub(super) fn password_hash(&self, zhibang: bool) -> Result<Option<String>> {
        let password = match &self.admin_password_file {
            Some(path) if path.as_os_str() == "-" && io::stdin().is_terminal() => {
                prompt_password()?
            }
            Some(path) if path.as_os_str() == "-" => read_password(io::stdin().lock())?,
            Some(path) => read_password(BufReader::new(File::open(path)?))?,
            None if zhibang
                && env::var_os("SALES_ADMIN_PASSWORD_HASH").is_none()
                && io::stdin().is_terminal() =>
            {
                prompt_password()?
            }
            None => return Ok(None),
        };
        super::auth::hash_password(&password)
            .map(Some)
            .map_err(|error| error.1.into())
    }
}

fn read_password(reader: impl BufRead) -> Result<String> {
    reader
        .lines()
        .next()
        .transpose()?
        .ok_or_else(|| "未读取到管理员密码".into())
}

fn prompt_password() -> Result<String> {
    let no_echo = NoEcho::new()?;
    eprint!(
        "请输入本地管理员密码（至少 {} 个字符）：",
        super::auth::MIN_ADMIN_PASSWORD_CHARS
    );
    io::stderr().flush()?;
    let password = read_password(io::stdin().lock());
    drop(no_echo);
    eprintln!();
    password
}

#[cfg(unix)]
struct NoEcho(libc::termios);

#[cfg(unix)]
impl NoEcho {
    fn new() -> io::Result<Self> {
        // The terminal settings are captured before disabling echo and restored on drop.
        unsafe {
            let mut original = std::mem::MaybeUninit::uninit();
            if libc::tcgetattr(libc::STDIN_FILENO, original.as_mut_ptr()) != 0 {
                return Err(io::Error::last_os_error());
            }
            let original = original.assume_init();
            let mut hidden = original;
            hidden.c_lflag &= !libc::ECHO;
            if libc::tcsetattr(libc::STDIN_FILENO, libc::TCSANOW, &hidden) != 0 {
                return Err(io::Error::last_os_error());
            }
            Ok(Self(original))
        }
    }
}

#[cfg(unix)]
impl Drop for NoEcho {
    fn drop(&mut self) {
        // Restore the original flags on both successful reads and read errors.
        unsafe { libc::tcsetattr(libc::STDIN_FILENO, libc::TCSANOW, &self.0) };
    }
}

#[cfg(windows)]
struct NoEcho(windows_sys::Win32::Foundation::HANDLE, u32);

#[cfg(windows)]
impl NoEcho {
    fn new() -> io::Result<Self> {
        use windows_sys::Win32::System::Console::{
            ENABLE_ECHO_INPUT, GetConsoleMode, GetStdHandle, STD_INPUT_HANDLE, SetConsoleMode,
        };
        // Console mode is restored on drop even if reading the password fails.
        unsafe {
            let handle = GetStdHandle(STD_INPUT_HANDLE);
            let mut original = 0;
            if GetConsoleMode(handle, &mut original) == 0
                || SetConsoleMode(handle, original & !ENABLE_ECHO_INPUT) == 0
            {
                return Err(io::Error::last_os_error());
            }
            Ok(Self(handle, original))
        }
    }
}

#[cfg(windows)]
impl Drop for NoEcho {
    fn drop(&mut self) {
        // Use the same console handle and mode acquired in the constructor.
        unsafe { windows_sys::Win32::System::Console::SetConsoleMode(self.0, self.1) };
    }
}

#[cfg(not(any(unix, windows)))]
struct NoEcho;

#[cfg(not(any(unix, windows)))]
impl NoEcho {
    fn new() -> io::Result<Self> {
        Err(io::Error::new(
            io::ErrorKind::Unsupported,
            "当前平台请使用 --admin-password-file",
        ))
    }
}
