import {test} from 'node:test';
import assert from 'node:assert/strict';
import {mkdtempSync,mkdirSync,writeFileSync,rmSync} from 'node:fs';
import {join,resolve} from 'node:path';
import {tmpdir} from 'node:os';
import {pathToFileURL} from 'node:url';
// Run: UNITLOUD_WEBUI_ROOT=/absolute/path/plugins/webui node --test <this-file>
const rootPath=process.env.UNITLOUD_WEBUI_ROOT;
assert.ok(rootPath,'set UNITLOUD_WEBUI_ROOT');
const {missingUnitTestDependency}=await import(pathToFileURL(resolve(rootPath,'frontend/tools/unit-suite.mjs')).href);
function fixture(run){
 const root=mkdtempSync(join(tmpdir(),'rex-unitloud-'));
 try{
  mkdirSync(join(root,'frontend/src'),{recursive:true});
  mkdirSync(join(root,'node_modules/vitest'),{recursive:true});
  writeFileSync(join(root,'frontend/src/example.test.ts'),'export {};');
  run(root);
 }finally{rmSync(root,{recursive:true,force:true});}
}
test('config dependency participates in preflight',()=>fixture(root=>{
 writeFileSync(join(root,'vite.config.ts'),"import {defineConfig} from 'vite'; export default defineConfig({});");
 assert.equal(missingUnitTestDependency(root),'vite');
}));
for(const [name,source] of [
 ['comment',"// import 'missing-comment-package';\nexport {};"],
 ['string',`const source = "import 'missing-example-package';"; export {source};`],
 ['template',"const source = `import 'missing-template-package';`; export {source};"],
 ['type-only',"import type {Example} from 'missing-types-package'; export {};"]
])test('non-runtime '+name+' is not a dependency',()=>fixture(root=>{
 writeFileSync(join(root,'frontend/src/example.test.ts'),source);
 assert.equal(missingUnitTestDependency(root),null);
}));
