// The repository's pinned dependency tree has no @types/node. These cases and
// auth-helpers use only this Node global; browser DOM types come from tsconfig.
declare const process: {env: Record<string, string | undefined>};
