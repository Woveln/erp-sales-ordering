// 版本号在构建时由 web/build.mjs 按 Cargo.toml 注入；单测直接跑源码时退回 dev。
export const APP_VERSION = typeof __APP_VERSION__ === 'undefined' ? 'dev' : __APP_VERSION__
