import {test} from 'node:test';
import assert from 'node:assert/strict';
import {mkdtempSync,mkdirSync,writeFileSync,rmSync} from 'node:fs';
import {join,resolve} from 'node:path';
import {tmpdir} from 'node:os';
import {pathToFileURL} from 'node:url';
const pkg=process.env.UNITLOUD_WEBUI_ROOT;
assert.ok(pkg,'set UNITLOUD_WEBUI_ROOT to the candidate plugins/webui directory');
const {missingUnitTestDependency}=await import(pathToFileURL(resolve(pkg,'frontend/tools/unit-suite.mjs')).href);
function preflight(source){
 const root=mkdtempSync(join(tmpdir(),'rex-unitloud-'));
 try{
  mkdirSync(join(root,'frontend/src'),{recursive:true});
  mkdirSync(join(root,'node_modules/vitest'),{recursive:true});
  writeFileSync(join(root,'frontend/src/example.test.ts'),source);
  return missingUnitTestDependency(root);
 }finally{rmSync(root,{recursive:true,force:true});}
}
for(const [name,source,want] of [
 ['default plus named types retains default runtime import',"import Runtime, {type T} from 'missing-runtime-package'; console.log(Runtime);",'missing-runtime-package'],
 ['named type-only export is erased',"export {type T} from 'missing-runtime-package';",null],
 ['bare Node builtin needs no package',"import {readFileSync} from 'fs'; console.log(readFileSync);",null],
 ['default-only runtime control',"import Runtime from 'missing-runtime-package'; console.log(Runtime);",'missing-runtime-package'],
 ['mixed named value and type control',"import {Runtime, type T} from 'missing-runtime-package'; console.log(Runtime);",'missing-runtime-package'],
 ['type-only import control',"import type {T} from 'missing-runtime-package';",null],
])test(name,()=>assert.equal(preflight(source),want));
