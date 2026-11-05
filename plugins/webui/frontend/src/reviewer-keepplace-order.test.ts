// @vitest-environment jsdom
import {afterEach, beforeEach, expect, it} from 'vitest';
import {FocusKeeper} from './focus-keeper';

let keeper: FocusKeeper;
const frames: Array<() => void> = [];
const $ = (id: string) => document.getElementById(id)!;
const mutations = async () => { await new Promise(resolve => setTimeout(resolve, 0)); };
const paint = async () => { await mutations(); while (frames.length) frames.shift()!(); await mutations(); };
beforeEach(() => {
  frames.length = 0;
  keeper = new FocusKeeper(document, {frame: run => frames.push(run), rendered: () => true});
});
afterEach(() => { keeper.stop(); document.body.innerHTML = ''; });

it('uses the next surviving control when the immediate next sibling also leaves', async () => {
  document.body.innerHTML = '<main><button id="before">before</button><button id="gone">gone</button><button id="next">next</button><button id="after">after</button></main>';
  keeper.start(); $('gone').focus(); $('gone').remove(); $('next').remove(); await paint();
  expect(document.activeElement).toBe($('after'));
});

it('uses the last surviving previous control when the immediate previous sibling also leaves', async () => {
  document.body.innerHTML = '<main><button id="first">first</button><button id="before">before</button><button id="previous">previous</button><button id="gone">gone</button></main>';
  keeper.start(); $('gone').focus(); $('gone').remove(); $('previous').remove(); await paint();
  expect(document.activeElement).toBe($('before'));
});

it.each(['same delivery', 'separate deliveries'])('retains the boundary when both adjacent siblings leave with %s', async order => {
  document.body.innerHTML = '<main><button id="first">first</button><button id="previous">previous</button><button id="gone">gone</button><button id="next">next</button><button id="after">after</button></main>';
  keeper.start(); $('gone').focus(); $('gone').remove();
  if (order === 'separate deliveries') await mutations();
  $('previous').remove(); $('next').remove(); await paint();
  expect(document.activeElement).toBe($('after'));
});

it('falls back to the outer region when the pane and its only control leave across deliveries', async () => {
  document.body.innerHTML = '<main id="outer"><section id="pane" style="overflow-y:auto"><button id="gone">gone</button></section></main>';
  keeper.start(); $('gone').focus(); $('gone').remove(); await mutations();
  $('pane').remove(); await paint();
  expect(document.activeElement).toBe($('outer'));
});

it.each(['same delivery', 'separate deliveries'])('recovers outside a removed pane with %s before paint', async order => {
  document.body.innerHTML = '<main><button id="before">before</button><section id="pane" style="overflow-y:auto"><button id="gone">gone</button><button id="inside">inside</button></section><button id="after">after</button></main>';
  keeper.start(); $('gone').focus(); $('gone').remove();
  if (order === 'separate deliveries') await mutations();
  $('pane').remove(); await paint();
  expect(document.activeElement).toBe($('after'));
});

it('a named target between observer deliveries still wins', async () => {
  document.body.innerHTML = '<main><section id="pane" style="overflow-y:auto"><button id="gone">gone</button></section><button id="named">named</button></main>';
  keeper.start(); $('gone').focus(); $('gone').remove(); await mutations();
  $('pane').remove(); $('named').focus(); await paint();
  expect(document.activeElement).toBe($('named'));
});

it('disabled lending survives unrelated changes until the control is enabled', async () => {
  document.body.innerHTML = '<main><section id="pane" style="overflow-y:auto"><button id="go">go</button><div id="rows"></div></section></main>';
  keeper.start(); $('go').focus(); ($('go') as HTMLButtonElement).disabled = true; await paint();
  expect(document.activeElement).toBe($('pane'));
  $('rows').append(document.createElement('p')); await paint();
  expect(document.activeElement).toBe($('pane'));
  ($('go') as HTMLButtonElement).disabled = false; await paint();
  expect(document.activeElement).toBe($('go'));
});
