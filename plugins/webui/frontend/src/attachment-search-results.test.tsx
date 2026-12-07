import {renderToStaticMarkup} from 'react-dom/server';
import {describe, expect, it} from 'vitest';
import {SearchResultBody} from './search';
import type {Message} from './types';
const result = (names: string[], text = 'body'): Message => ({content:{text,format:'text/plain'}, attachments:names.map((file_name,i)=>({id:`att_${i}`,file_name})), search_excerpt:{text,ranges:[],text_start:0,cut_before:false,cut_after:false},search_files:names.map((_,i)=>({attachment_id:`att_${i}`,ranges:[[0,2]]}))} as unknown as Message);
describe('Attachment search results',()=>{
 it('omits the files line for a text-only match',()=>{const m=result([]);expect(renderToStaticMarkup(<SearchResultBody message={m} excerpt={<>body</>}/>)).not.toContain('search-files')});
 it('marks code points and multiple spans literally',()=>{const m=result(['😀Résumé.pdf']);m.search_files![0].ranges=[[0,1],[1,7]];const html=renderToStaticMarkup(<SearchResultBody message={m}/>);expect(html).toContain('<mark>😀</mark><mark>Résumé</mark>.pdf')});
 it('shows three names and a remainder, with every name in title',()=>{const m=result(['ab1','ab2','ab3','ab4']);const html=renderToStaticMarkup(<SearchResultBody message={m}/>);expect(html).toContain('title="ab1, ab2, ab3, ab4"');expect(html).toContain(' and 1 more');expect(html).not.toContain('<mark>ab</mark>4')});
 it('replaces an empty text excerpt with the file line',()=>{const html=renderToStaticMarkup(<SearchResultBody message={result(['ab.pdf'],'')} excerpt={<>No excerpt</>}/>);expect(html).toContain('search-files');expect(html).not.toContain('No excerpt');expect(html).not.toContain('search-excerpt');expect(html).toContain('search-file-name')});
 it('retains the full long name as the ellipsis tooltip',()=>{const name='ab'.repeat(100);expect(renderToStaticMarkup(<SearchResultBody message={result([name])}/>)).toContain(`title="${name}"`)});
});
