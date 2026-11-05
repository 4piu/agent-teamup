export const unitTestExclude: string[];
export const unitTestEnvironment: string;
export const unitTestInclude: string[];
export const unitTestRoot: string;
export function findUnitTestFiles(pkgRoot: string): string[];
export function missingUnitTestDependency(pkgRoot: string): string | null;
