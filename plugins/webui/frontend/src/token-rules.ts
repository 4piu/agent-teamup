// The static check for the design tokens (AT-62 C1): outside the token files, a stylesheet may not carry a raw
// colour, border-radius, box-shadow, font-size or z-index. A new legitimate value becomes a token, never an exception.

/** The files that define tokens, and so may hold raw values. */
export const tokenFiles = ["tokens.css", "accent-presets.css"];

const keyword = /^(inherit|initial|unset|revert)$/;
const colourFunction = /(?<![-\w])(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix)\(/i;
const named = /\b(aliceblue|antiquewhite|aqua|aquamarine|azure|beige|bisque|black|blanchedalmond|blue|blueviolet|brown|burlywood|cadetblue|chartreuse|chocolate|coral|cornflowerblue|cornsilk|crimson|cyan|darkblue|darkcyan|darkgray|darkgreen|darkgrey|darkorange|darkred|dimgray|dimgrey|firebrick|fuchsia|gainsboro|gold|goldenrod|gray|green|grey|hotpink|indigo|ivory|khaki|lavender|lime|magenta|maroon|navy|olive|orange|orchid|pink|plum|purple|red|rosybrown|royalblue|salmon|silver|skyblue|slateblue|slategray|snow|steelblue|tan|teal|tomato|turquoise|violet|wheat|white|whitesmoke|yellow)\b/i;
const colourProperty = /^(color|background|background-color|border(-(top|right|bottom|left|block|inline)(-(start|end))?)?(-color)?|outline(-color)?|fill|stroke|caret-color|text-decoration(-color)?|accent-color|column-rule(-color)?)$/;

/** Removes comments and returns `[selector, property, value]` for each declaration. */
export function declarations(css: string): Array<{selector: string; property: string; value: string}> {
  const text = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const found: Array<{selector: string; property: string; value: string}> = [];
  const stack: string[] = [];
  let buffer = "";
  for (const character of text) {
    if (character === "{") { stack.push(buffer.trim()); buffer = ""; }
    else if (character === "}") { if (buffer.trim()) push(buffer); stack.pop(); buffer = ""; }
    else if (character === ";") { push(buffer); buffer = ""; }
    else buffer += character;
  }
  function push(raw: string) {
    const index = raw.indexOf(":");
    if (index < 0 || stack.length === 0 || stack.at(-1)!.startsWith("@keyframes")) return;
    found.push({selector: stack.at(-1)!, property: raw.slice(0, index).trim().toLowerCase(), value: raw.slice(index + 1).replace(/!important/i, "").trim()});
  }
  return found;
}

const onlyTokens = (value: string, prefix: string) => {
  const rest = value.replace(new RegExp(`var\\(--${prefix}[a-z0-9-]*\\)`, "g"), "").replace(/calc\(|\)|[\s*+/-]|\d+(\.\d+)?/g, "");
  return rest === "";
};

export function violations(css: string, file = "stylesheet"): string[] {
  const out: string[] = [];
  for (const {selector, property, value} of declarations(css)) {
    if (property.startsWith("--")) continue;
    const where = `${file}: ${selector} { ${property}: ${value} }`;
    // Colours: hex, colour functions with literal arguments, and named colours in a colour property.
    if (/#[0-9a-f]{3,8}\b/i.test(value.replace(/url\([^)]*\)/g, ""))) out.push(`raw hex colour in ${where}`);
    for (const match of value.matchAll(new RegExp(colourFunction.source, "gi"))) {
      const start = match.index! + match[0].length;
      let depth = 1, end = start;
      while (end < value.length && depth > 0) { if (value[end] === "(") depth++; else if (value[end] === ")") depth--; end++; }
      const inner = value.slice(start, end - 1).replace(/var\([^)]*\)/g, "").replace(/[\s,/]/g, "");
      if (inner !== "") out.push(`raw colour function in ${where}`);
    }
    if (colourProperty.test(property) && named.test(value.replace(/var\([^)]*\)/g, ""))) out.push(`named colour in ${where}`);
    if (/radius$/.test(property)) {
      for (const part of value.split(/\s+/)) if (!(part === "0" || part === "50%" || part === "999px" || keyword.test(part) || /^var\(--radius[a-z-]*\)$/.test(part) || (part.startsWith("calc(") && onlyTokens(part, "radius")))) out.push(`raw radius in ${where}`);
    } else if (property === "box-shadow") {
      if (!(value === "none" || keyword.test(value) || value.split(",").every((part) => /^\s*var\(--shadow[a-z-]*\)\s*$/.test(part)))) out.push(`raw shadow in ${where}`);
    } else if (property === "font-size") {
      if (!(keyword.test(value) || /^var\(--text-[a-z0-9]+\)$/.test(value) || (value.startsWith("calc(") && onlyTokens(value, "text")))) out.push(`raw font-size in ${where}`);
    } else if (property === "z-index") {
      if (!(value === "0" || value === "auto" || keyword.test(value) || /^var\(--z-[a-z]+\)$/.test(value) || (value.startsWith("calc(") && onlyTokens(value, "z-")))) out.push(`raw z-index in ${where}`);
    }
  }
  return out;
}
