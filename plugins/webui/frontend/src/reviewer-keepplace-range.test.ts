// @vitest-environment jsdom
import {afterEach, beforeEach, expect, it} from 'vitest';
import {FocusKeeper} from './focus-keeper';

let keeper: FocusKeeper;
const frames: Array<() => void> = [];
const $ = (id: string) => document.getElementById(id)!;
const paint = async () => {
  await new Promise(resolve => setTimeout(resolve, 0));
  while (frames.length) frames.shift()!();
  await new Promise(resolve => setTimeout(resolve, 0));
};
beforeEach(() => {
  frames.length = 0;
  document.body.innerHTML = '<main><button id="first">first</button><button id="focused">focused</button><button id="after">after</button></main>';
  keeper = new FocusKeeper(document, {frame: run => frames.push(run), rendered: () => true});
  keeper.start(); $('focused').focus();
});
afterEach(() => { keeper.stop(); document.body.innerHTML = ''; });

it.each(['immediately before', 'earlier', 'after'])('uses current document order after a healthy-focus insertion %s the focused control', async where => {
  const inserted = document.createElement('button'); inserted.id = 'inserted'; inserted.textContent = 'inserted';
  if (where === 'immediately before') $('focused').before(inserted);
  else if (where === 'earlier') $('first').before(inserted);
  else $('after').after(inserted);
  await paint();
  expect(document.activeElement).toBe($('focused'));
  expect(frames).toHaveLength(0);
  $('focused').remove(); await paint();
  expect(document.activeElement).toBe($('after'));
});

it('uses the actual last predecessor if a new predecessor was inserted under healthy focus', async () => {
  $('after').remove();
  const inserted = document.createElement('button'); inserted.id = 'inserted'; inserted.textContent = 'inserted';
  $('focused').before(inserted); await paint();
  expect(document.activeElement).toBe($('focused'));
  $('focused').remove(); await paint();
  expect(document.activeElement).toBe($('inserted'));
});

it('focus moved after insertion establishes a new place', async () => {
  const inserted = document.createElement('button'); inserted.id = 'inserted';
  $('focused').before(inserted); await paint();
  $('first').focus(); $('focused').focus(); $('focused').remove(); await paint();
  expect(document.activeElement).toBe($('after'));
});
