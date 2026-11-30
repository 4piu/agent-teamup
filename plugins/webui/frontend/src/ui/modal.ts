/**
 * An open modal dialog or sheet of the kit. The popup carries `open` while it is on the page and Base UI's `data-open` while it is
 * open: a part that has started to close keeps `open` until its close motion ends but has lost `data-open`, and it is no longer a
 * modal (AT-364, MO-2: closing never blocks keyboard input).
 */
export const openModalSelector = '[data-slot="dialog-content"][open][data-open],[data-slot="sheet-content"][open][data-open]';
