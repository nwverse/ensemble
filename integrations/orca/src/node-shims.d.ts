// The few Node built-ins src/local.ts uses, typed here because a plugin has no @types/node. Types only: the worker
// runs in Node, where these modules exist.
declare module 'node:child_process' {
  export function spawn(command: string, args: readonly string[], options?: Record<string, unknown>): {
    unref(): void
    on(event: string, listener: (...args: any[]) => void): unknown
  }
}
declare module 'node:os' {
  export function homedir(): string
}
declare module 'node:path' {
  type PathApi = { join(...parts: string[]): string }
  export const posix: PathApi
  export const win32: PathApi
}
