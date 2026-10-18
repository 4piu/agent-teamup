// The static check for the design tokens (AT-62 C1): outside the token files, a stylesheet may not carry a raw
// colour (also inside a custom property), border-radius, box-shadow, font-size, z-index, padding/margin/gap or
// transition/animation duration and easing. A new legitimate value becomes a token, never an exception.

/** The files that define tokens, and so may hold raw values. */
export const tokenFiles = ["tokens.css", "accent-presets.css"];

const keyword = /^(inherit|initial|unset|revert)$/;
const colourFunction = /(?<![-\w])(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix)\(/i;
/** Every CSS named colour, so a raw colour cannot hide behind a word such as rebeccapurple. */
export const namedColours = ["aliceblue", "antiquewhite", "aqua", "aquamarine", "azure", "beige", "bisque", "black", "blanchedalmond", "blue", "blueviolet", "brown", "burlywood", "cadetblue", "chartreuse", "chocolate", "coral", "cornflowerblue", "cornsilk", "crimson", "cyan", "darkblue", "darkcyan", "darkgoldenrod", "darkgray", "darkgreen", "darkgrey", "darkkhaki", "darkmagenta", "darkolivegreen", "darkorange", "darkorchid", "darkred", "darksalmon", "darkseagreen", "darkslateblue", "darkslategray", "darkslategrey", "darkturquoise", "darkviolet", "deeppink", "deepskyblue", "dimgray", "dimgrey", "dodgerblue", "firebrick", "floralwhite", "forestgreen", "fuchsia", "gainsboro", "ghostwhite", "gold", "goldenrod", "gray", "green", "greenyellow", "grey", "honeydew", "hotpink", "indianred", "indigo", "ivory", "khaki", "lavender", "lavenderblush", "lawngreen", "lemonchiffon", "lightblue", "lightcoral", "lightcyan", "lightgoldenrodyellow", "lightgray", "lightgreen", "lightgrey", "lightpink", "lightsalmon", "lightseagreen", "lightskyblue", "lightslategray", "lightslategrey", "lightsteelblue", "lightyellow", "lime", "limegreen", "linen", "magenta", "maroon", "mediumaquamarine", "mediumblue", "mediumorchid", "mediumpurple", "mediumseagreen", "mediumslateblue", "mediumspringgreen", "mediumturquoise", "mediumvioletred", "midnightblue", "mintcream", "mistyrose", "moccasin", "navajowhite", "navy", "oldlace", "olive", "olivedrab", "orange", "orangered", "orchid", "palegoldenrod", "palegreen", "paleturquoise", "palevioletred", "papayawhip", "peachpuff", "peru", "pink", "plum", "powderblue", "purple", "rebeccapurple", "red", "rosybrown", "royalblue", "saddlebrown", "salmon", "sandybrown", "seagreen", "seashell", "sienna", "silver", "skyblue", "slateblue", "slategray", "slategrey", "snow", "springgreen", "steelblue", "tan", "teal", "thistle", "tomato", "turquoise", "violet", "wheat", "white", "whitesmoke", "yellow", "yellowgreen"];
const named = new RegExp(`(?<![-\\w])(${namedColours.join("|")})(?![-\\w])`, "i");
const colourProperty = /^(color|background(-color|-image)?|border(-(top|right|bottom|left|block|inline)(-(start|end))?)?(-color)?|outline(-color)?|fill|stroke|caret-color|text-decoration(-color)?|accent-color|column-rule(-color)?|scrollbar-color|text-shadow|box-shadow|filter|backdrop-filter|mask(-image)?)$/;
const spaceProperty = /^((scroll-)?(padding|margin)(-(top|right|bottom|left|block|inline)(-(start|end))?)?|(row-|column-)?gap)$/;
const motionProperty = /^(transition|animation)(-(duration|delay|timing-function))?$/;

/** Splits a value into its space-separated parts, keeping parenthesised groups whole and dropping list commas. */
function components(value: string): string[] {
  const parts: string[] = [];
  let depth = 0, current = "";
  for (const character of value) {
    if (character === "(") depth++;
    if (character === ")") depth--;
    if ((/\s/.test(character) || (character === "," && depth === 0)) && depth === 0) { if (current) parts.push(current); current = ""; } else current += character;
  }
  if (current) parts.push(current);
  return parts;
}

/** The CSS viewport-relative units: plain, small, large and dynamic, in width, height, min, max and logical axes. */
export const viewportUnits = ["", "s", "l", "d"].flatMap((prefix) => ["w", "h", "min", "max", "i", "b"].map((axis) => prefix + "v" + axis)).join("|");
const relativeLength = new RegExp(`^-?\\d+(\\.\\d+)?(%|${viewportUnits})$`);

/** A spacing part is fine when it is zero, auto, a hairline, relative to something else, or a token. */
function spaceOK(part: string): boolean {
  if (part === "0" || part === "auto" || keyword.test(part) || /^-?1px$/.test(part) || relativeLength.test(part)) return true;
  if (/^var\(--[a-z0-9_-]+\)$/.test(part)) return true;
  if (!/^(calc|min|max|clamp)\(/.test(part)) return false;
  const rest = part.replace(new RegExp(`var\\(--[a-z0-9_-]+(,[^)]*)?\\)|env\\([^)]*\\)|\\d+(\\.\\d+)?(%|${viewportUnits})?`, "g"), "").replace(/(calc|min|max|clamp)\(|[)\s,*+/-]/g, "");
  return rest === "";
}

/** A motion part is fine unless it is a literal duration (other than 0s) or a literal easing curve. */
function motionOK(part: string): boolean {
  if (part === "0s") return true;
  if (/^-?\d*\.?\d+m?s$/.test(part)) return false;
  return !/^(ease|ease-in|ease-out|ease-in-out|cubic-bezier\(.*|steps\(.*)$/.test(part);
}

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
    const where = `${file}: ${selector} { ${property}: ${value} }`;
    const bare = value.replace(/url\([^)]*\)/g, "").replace(/"[^"]*"|'[^']*'/g, "");
    // Colours: hex and colour functions with literal arguments anywhere (a custom property included), and named
    // colours in a colour property, a custom property or a gradient.
    if (/#[0-9a-f]{3,8}\b/i.test(bare)) out.push(`raw hex colour in ${where}`);
    for (const match of bare.matchAll(new RegExp(colourFunction.source, "gi"))) {
      const start = match.index! + match[0].length;
      let depth = 1, end = start;
      while (end < bare.length && depth > 0) { if (bare[end] === "(") depth++; else if (bare[end] === ")") depth--; end++; }
      const inner = bare.slice(start, end - 1).replace(/var\([^)]*\)/g, "").replace(/[\s,/]/g, "");
      if (inner !== "") out.push(`raw colour function in ${where}`);
    }
    if ((colourProperty.test(property) || property.startsWith("--") || /gradient\(/.test(bare)) && named.test(bare.replace(/var\([^)]*\)/g, ""))) out.push(`named colour in ${where}`);
    if (property.startsWith("--")) continue;
    if (spaceProperty.test(property) && !components(bare).every(spaceOK)) out.push(`raw spacing in ${where}`);
    if (motionProperty.test(property) && !components(bare).every(motionOK)) out.push(`raw motion in ${where}`);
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
