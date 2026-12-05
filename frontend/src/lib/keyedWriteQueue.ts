export function createKeyedWriteQueue() {
  const tails = new Map<string, Promise<void>>()

  function settled(key: string): Promise<void> {
    return tails.get(key) ?? Promise.resolve()
  }

  function enqueue<T>(key: string, write: () => Promise<T>): Promise<T> {
    const result = settled(key).then(write)
    const release = () => {
      if (tails.get(key) === tail) tails.delete(key)
    }
    const tail = result.then(release, release)
    tails.set(key, tail)
    return result
  }

  return { enqueue }
}
