import AxeBuilder from '@axe-core/playwright';
import ts from 'typescript';
import {readFileSync, readdirSync} from 'node:fs';
import {dirname, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {execFileSync} from 'node:child_process';
import vm from 'node:vm';
import assert from 'node:assert/strict';
const repo=resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const baseline=process.argv[2]??'572c014d';
const candidate=process.argv[3];
function chains(file,source){
 const ast=ts.createSourceFile(file,source,ts.ScriptTarget.Latest,true),out=[];
 const visit=node=>{if(ts.isCallExpression(node)&&ts.isPropertyAccessExpression(node.expression)&&node.expression.name.text==='analyze')out.push(node.expression.expression.getText(ast));ts.forEachChild(node,visit);};visit(ast);return out;
}
const evaluate=expression=>{const value=vm.runInNewContext(expression,{AxeBuilder,page:{},tags:['original-tag'],scope:'.original-scope',axeTarget:'.original-target'});return JSON.parse(JSON.stringify({option:value.option,includes:value.includes,excludes:value.excludes}));};
const results=[];
for(const file of readdirSync(repo+'/plugins/webui/browser-tests').filter(x=>x.endsWith('.ts'))){
 const source=candidate?execFileSync('git',['show',candidate+':plugins/webui/browser-tests/'+file],{cwd:repo,encoding:'utf8'}):readFileSync(repo+'/plugins/webui/browser-tests/'+file,'utf8');if(!source.includes('new AxeBuilder'))continue;
 const before=chains(file,execFileSync('git',['show',baseline+':plugins/webui/browser-tests/'+file],{cwd:repo,encoding:'utf8'}));
 const after=chains(file,source);assert.equal(after.length,before.length);
 for(let i=0;i<after.length;i++){
  const base=evaluate(before[i]),actual=evaluate(after[i]);
  const resultTypes=after[i].includes('"incomplete"')?['violations','incomplete']:['violations'];
  assert.deepEqual(actual,{...base,option:{...base.option,resultTypes}},file+':'+i);
  results.push({file,call:i,runOnly:actual.option.runOnly,includes:actual.includes,excludes:actual.excludes,resultTypes});
 }
}
assert.equal(results.length,62);console.log(JSON.stringify({baseline,candidate:candidate??'working-tree',calls:results.length,method:'Execute baseline and candidate AST receiver chains with installed AxeBuilder, without analyze/browser. Identical sentinel values for lexical variables.',results},null,2));
