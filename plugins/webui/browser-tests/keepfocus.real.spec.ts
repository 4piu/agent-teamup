import {test, expect, openRoom} from './shell-and-storage-fixture';

test.afterEach(async ({page}, info) => {
  await info.attach('focus-transition-events', {contentType:'application/json', body:JSON.stringify({head:process.env.TEAMUP_REAL_BROWSER_PRODUCT_HEAD, viewport:page.viewportSize(), events:await page.evaluate(() => (window as any).__keepfocusEvents ?? [])})});
});

for (const trigger of ['Enter', 'wheel'] as const) {
  test(`${trigger} preserves focused Jump to latest until next Tab`, async ({page, room, agent}, info) => {
    test.setTimeout(90_000);
    const session = await room.coreCall<any>('POST', '/v1/sessions/operator', {connector_protocol: 1, attach_human: true});
    expect(session.status).toBe(201);
    const handle = session.body.session_handle;
    const snapshot = await room.coreCall<any>('GET', '/v1/snapshot', undefined, handle);
    expect(snapshot.status).toBe(200);
    const channel = snapshot.body.channels.find((value: any) => value.global);
    for (let index = 0; index < 35; index++) {
      const sent = await room.coreCall('POST', '/v1/messages', {
        channel_id: channel.id, recipient_member_ids: [agent.id], priority: 'normal',
        content: {format: 'text/plain', text: `Focus history ${index}. A real message long enough to wrap on the narrow phone viewport.\nSecond line of the message.`}
      }, handle, {'Idempotency-Key': `keepfocus-${index}`});
      expect(sent.status).toBe(201);
    }
    await openRoom(page, room);
    const scroller = page.locator('#message-scroller');
    await expect.poll(() => scroller.evaluate(element => element.scrollHeight - element.clientHeight)).toBeGreaterThan(100);
    const box = await scroller.boundingBox();
    await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
    await page.mouse.wheel(0, -10000);
    const latest = page.getByRole('button', {name: 'Jump to latest', exact: true});
    await expect(latest).toBeVisible();
    // Enter the button by native Tab from its predecessor, and keep a handle
    // so an unmount/replacement cannot accidentally satisfy the focus check.
    const neighbours = await latest.evaluateHandle(button => {
      const stops = [...document.querySelectorAll<HTMLElement>('button,input,select,textarea,a[href],[tabindex]')]
        .filter(element => element.tabIndex >= 0 && !element.matches(':disabled') && !element.closest('[inert]') && element.getClientRects().length > 0 && getComputedStyle(element).visibility !== 'hidden');
      const index = stops.indexOf(button as HTMLElement);
      return {previous: stops[index - 1], next: stops[index + 1]};
    });
    const previous = (await neighbours.getProperty('previous')).asElement()!;
    const next = (await neighbours.getProperty('next')).asElement()!;
    expect(previous).toBeTruthy(); expect(next).toBeTruthy();
    await previous.evaluate(element => (element as HTMLElement).focus({preventScroll:true})); await page.keyboard.press('Tab'); await expect(latest).toBeFocused();
    const focused = await latest.elementHandle();
    await page.evaluate(() => {
      const events: unknown[] = []; (window as any).__keepfocusEvents = events;
      document.addEventListener('focusout', event => events.push({target: (event.target as Element)?.outerHTML?.slice(0,300), related: (event.relatedTarget as Element)?.outerHTML?.slice(0,300) ?? null}), true);
    });
    if (trigger === 'Enter') await page.keyboard.press('Enter');
    else await page.mouse.wheel(0, 100000);
    await expect.poll(() => scroller.evaluate(element => Math.abs(element.scrollHeight - element.clientHeight - element.scrollTop))).toBeLessThanOrEqual(2);
    await expect(latest).toBeFocused();
    await expect(latest).toHaveAccessibleName('Jump to latest');
    expect(await focused!.evaluate(element => element.isConnected && element === document.activeElement)).toBe(true);
    expect(await page.evaluate(() => (window as any).__keepfocusEvents)).toEqual([]);
    await page.keyboard.press('Tab');
    expect(await next.evaluate(element => element === document.activeElement), 'next Tab reaches the following control').toBe(true);
    await expect(latest).toHaveCount(0);
    await info.attach('focus-evidence', {contentType: 'application/json', body: JSON.stringify({head: process.env.TEAMUP_REAL_BROWSER_PRODUCT_HEAD, trigger, viewport: page.viewportSize(), next: await next.evaluate(element => ({tag:element.tagName, label:element.getAttribute('aria-label'), text:element.textContent})), events: await page.evaluate(() => (window as any).__keepfocusEvents)})});
  });
}
