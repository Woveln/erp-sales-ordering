#!/usr/bin/env node
// 以 Docker 官方默认 seccomp 白名单为基线生成旧内核对照配置，只改动目标 syscall 的 errno，
// 不放宽默认白名单。用法：make-seccomp-profile.mjs <base.json> <out.json> <clone3 errno> [getrandom-enosys]
import { createHash } from 'node:crypto'
import { readFileSync, writeFileSync } from 'node:fs'

const DOCKER_DEFAULT_SHA256 = 'f559976b7aabbc55ec87cbfde3f036eca57b314b948afe782ea73fefe2fec5b9'
const [, , basePath, outputPath, clone3Arg, getrandomMode] = process.argv
if (!basePath || !outputPath || !clone3Arg) {
  throw new Error('用法：make-seccomp-profile.mjs <base.json> <out.json> <clone3 errno> [getrandom-enosys]')
}
const clone3Errno = Number(clone3Arg)
if (!Number.isInteger(clone3Errno) || clone3Errno < 1 || clone3Errno > 4095) {
  throw new Error('clone3 errno 无效：' + clone3Arg)
}

const raw = readFileSync(basePath)
const baseDigest = createHash('sha256').update(raw).digest('hex')
if (baseDigest !== DOCKER_DEFAULT_SHA256) {
  throw new Error('Docker 默认 seccomp 基线摘要不符：' + baseDigest)
}
const profile = JSON.parse(raw)
if (profile.defaultAction !== 'SCMP_ACT_ERRNO' || profile.defaultErrnoRet !== 1 ||
  !Array.isArray(profile.syscalls) || !Array.isArray(profile.archMap)) {
  throw new Error('基线不是 Docker 默认拒绝型 seccomp 配置')
}

const withGetrandom = getrandomMode === 'getrandom-enosys'
if (getrandomMode && !withGetrandom) throw new Error('未知模式：' + getrandomMode)

let clone3Found = false
const syscalls = []
for (const rule of profile.syscalls) {
  if (!Array.isArray(rule.names)) {
    syscalls.push(rule)
    continue
  }
  if (rule.names.includes('clone3')) {
    if (rule.action === 'SCMP_ACT_ERRNO') {
      rule.errnoRet = clone3Errno
      clone3Found = true
      syscalls.push(rule)
      continue
    }
    rule.names = rule.names.filter(name => name !== 'clone3')
  }
  if (withGetrandom && rule.names.includes('getrandom')) {
    rule.names = rule.names.filter(name => name !== 'getrandom')
  }
  if (rule.names.length > 0) syscalls.push(rule)
}
if (!clone3Found) {
  syscalls.push({
    names: ['clone3'], action: 'SCMP_ACT_ERRNO', errnoRet: clone3Errno,
    excludes: { caps: ['CAP_SYS_ADMIN'] },
  })
}
if (withGetrandom) {
  syscalls.push({ names: ['getrandom'], action: 'SCMP_ACT_ERRNO', errnoRet: 38 })
}
profile.syscalls = syscalls
writeFileSync(outputPath, JSON.stringify(profile) + '\n', { mode: 0o644 })
