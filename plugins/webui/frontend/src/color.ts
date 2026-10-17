// OKLCH colour maths for the design tokens: parsing, gamut mapping into sRGB and WCAG contrast.
// The tokens are written in oklch(), so the contrast checks must compute what a browser paints:
// out-of-gamut colours are mapped into sRGB by reducing chroma (CSS Color 4), not clipped.

export interface RGB { r: number; g: number; b: number; a: number }
export interface OKLCH { l: number; c: number; h: number; a: number }

const clamp01 = (value: number) => Math.min(1, Math.max(0, value));
const toLinear = (value: number) => value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
const fromLinear = (value: number) => value <= 0.0031308 ? 12.92 * value : 1.055 * value ** (1 / 2.4) - 0.055;

/** Linear sRGB for an OKLCH colour, possibly outside [0, 1]. */
function oklchToLinear(l: number, c: number, h: number): [number, number, number] {
  const a = c * Math.cos(h * Math.PI / 180), b = c * Math.sin(h * Math.PI / 180);
  const l_ = (l + 0.3963377774 * a + 0.2158037573 * b) ** 3;
  const m_ = (l - 0.1055613458 * a - 0.0638541728 * b) ** 3;
  const s_ = (l - 0.0894841775 * a - 1.2914855480 * b) ** 3;
  return [4.0767416621 * l_ - 3.3077115913 * m_ + 0.2309699292 * s_, -1.2684380046 * l_ + 2.6097574011 * m_ - 0.3413193965 * s_, -0.0041960863 * l_ - 0.7034186147 * m_ + 1.7076147010 * s_];
}
const inGamut = (rgb: number[]) => rgb.every((value) => value >= -0.0005 && value <= 1.0005);

/** The displayed sRGB colour: chroma is reduced until the colour fits, keeping lightness and hue. */
export function oklchToRGB({l, c, h, a}: OKLCH): RGB {
  let linear = oklchToLinear(l, c, h);
  if (!inGamut(linear) && l > 0 && l < 1) {
    let low = 0, high = c;
    for (let step = 0; step < 24; step++) {
      const mid = (low + high) / 2;
      if (inGamut(oklchToLinear(l, mid, h))) low = mid; else high = mid;
    }
    linear = oklchToLinear(l, low, h);
  }
  const [r, g, b] = linear.map((value) => clamp01(fromLinear(clamp01(value))));
  return {r, g, b, a};
}

/** Parses `oklch(L C H [/ A])` (L a number or a percentage), `rgb()`/`rgba()`, `color(srgb r g b)` and `#rgb`, `#rrggbb`, `#rrggbbaa`. */
export function parseColor(text: string): RGB {
  const value = text.trim();
  const ok = /^oklch\(\s*([\d.]+)(%?)\s+([\d.]+)\s+([\d.]+)(?:deg)?\s*(?:\/\s*([\d.]+)(%?))?\s*\)$/i.exec(value);
  if (ok) return oklchToRGB({l: Number(ok[1]) / (ok[2] ? 100 : 1), c: Number(ok[3]), h: Number(ok[4]), a: ok[5] === undefined ? 1 : Number(ok[5]) / (ok[6] ? 100 : 1)});
  // What a browser reports for a computed colour: rgb()/rgba() and color(srgb ...), as well as the authored oklch().
  const legacy = /^rgba?\(\s*([\d.]+)[\s,]+([\d.]+)[\s,]+([\d.]+)\s*(?:[,/]\s*([\d.]+)(%?))?\s*\)$/i.exec(value);
  if (legacy) return {r: Number(legacy[1]) / 255, g: Number(legacy[2]) / 255, b: Number(legacy[3]) / 255, a: legacy[4] === undefined ? 1 : Number(legacy[4]) / (legacy[5] ? 100 : 1)};
  const srgb = /^color\(\s*srgb\s+([\d.]+)\s+([\d.]+)\s+([\d.]+)\s*(?:\/\s*([\d.]+)(%?))?\s*\)$/i.exec(value);
  if (srgb) return {r: Number(srgb[1]), g: Number(srgb[2]), b: Number(srgb[3]), a: srgb[4] === undefined ? 1 : Number(srgb[4]) / (srgb[5] ? 100 : 1)};
  const hex = /^#([0-9a-f]{3,8})$/i.exec(value);
  if (hex) {
    let digits = hex[1];
    if (digits.length === 3 || digits.length === 4) digits = [...digits].map((digit) => digit + digit).join("");
    const byte = (index: number) => parseInt(digits.slice(index * 2, index * 2 + 2), 16) / 255;
    return {r: byte(0), g: byte(1), b: byte(2), a: digits.length === 8 ? byte(3) : 1};
  }
  throw new Error(`Cannot parse the colour "${text}".`);
}

/** The colour as painted over an opaque background. */
export function over(foreground: RGB, background: RGB): RGB {
  const a = foreground.a;
  return {r: foreground.r * a + background.r * (1 - a), g: foreground.g * a + background.g * (1 - a), b: foreground.b * a + background.b * (1 - a), a: 1};
}

export function luminance({r, g, b}: RGB): number { return 0.2126 * toLinear(r) + 0.7152 * toLinear(g) + 0.0722 * toLinear(b); }

/** WCAG 2.x contrast ratio; a translucent foreground is first composited over the background. */
export function contrast(foreground: RGB, background: RGB): number {
  const top = luminance(over(foreground, background)), bottom = luminance(background);
  return (Math.max(top, bottom) + 0.05) / (Math.min(top, bottom) + 0.05);
}

export const oklch = (l: number, c: number, h: number) => `oklch(${+l.toFixed(3)} ${+c.toFixed(3)} ${+h.toFixed(1)})`;

/** A parsed colour as 0 to 255 channels, for specs that read computed styles. */
export function channels(text: string): [number, number, number] { const {r, g, b} = parseColor(text); return [r * 255, g * 255, b * 255]; }
