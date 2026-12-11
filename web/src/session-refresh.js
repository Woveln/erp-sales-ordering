/**
 * 单飞（single-flight）：同一时刻只允许一个会话刷新在途；并发 403 共享同一个 Promise，
 * 成功后清空，失败也清空以便用户点「重试」重新发起。纯函数工厂便于单测直接断言。
 */
export function createSingleFlight() {
  let current = null
  return function run(task) {
    if (current) return current
    const promise = Promise.resolve().then(task).finally(() => {
      if (current === promise) current = null
    })
    current = promise
    return promise
  }
}
