// Bounds work that cannot be cancelled and has no timeout of its own, such as
// a wallet app that never answers or an SDK call on a dead connection. The work
// keeps running after the deadline; its late result is dropped here.
export function withDeadline<T>(
  work: Promise<T>,
  timeoutMs: number,
  onExpire: () => Error,
): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = setTimeout(() => reject(onExpire()), timeoutMs);
    void work.then(resolve, reject).finally(() => clearTimeout(timer));
  });
}
