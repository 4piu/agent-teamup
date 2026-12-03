export type Finding = {file: string; line: number; kind: string; text: string};
export const textProps: Set<string>;
export const textModules: Set<string>;
export function scanSource(path: string, source: string, options?: {textModule?: boolean}): Finding[];
export function sourceFiles(root: string): string[];
