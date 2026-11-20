import {readdirSync, readFileSync, statSync} from "node:fs";
import {describe, expect, it} from "vitest";
import {classAllowList, classFindings, classViolation, utilityOf} from "./class-rules";

const dir = new URL("./", import.meta.url);
/** Every file under src/, as a path relative to it. */
const walk = (folder = ""): string[] => readdirSync(new URL(folder, dir)).flatMap((name) => statSync(new URL(`${folder}${name}`, dir)).isDirectory() ? walk(`${folder}${name}/`) : [`${folder}${name}`]);
const sources = walk().filter((file) => file.endsWith(".tsx") && !file.endsWith(".test.tsx"));

describe("the token rule over class names (DS-8)", () => {
  it("refuses an arbitrary value and Tailwind's own z-index, shadow, duration, font-size and colour classes", () => {
    for (const token of ["h-[3px]", "bg-[#fff]", "text-[13px]", "md:w-[calc(100%-1rem)]", "after:content-['']", "[mask-type:luminance]", "z-50", "-z-10", "hover:z-10", "shadow-xl", "duration-200", "delay-75", "text-3xl", "bg-red-500", "text-white", "border-black/10", "ring-blue-500/50", "bg-mauve-500", "inset-shadow-sm", "drop-shadow-lg", "text-shadow-lg"]) {
      expect(classViolation(token), token).toBeTruthy();
    }
    expect(classFindings("planted.tsx", `export const A = () => <div className="flex h-[3px] z-50 bg-primary" />;`)).toEqual([
      expect.objectContaining({token: "h-[3px]", rule: "arbitrary value"}), expect.objectContaining({token: "z-50", rule: "z-index"})]);
  });
  it("accepts our scales and arbitrary variants", () => {
    for (const token of ["z-modal", "z-toast", "shadow-md", "shadow-none", "duration-fast", "text-sm", "text-xs", "text-lg", "text-primary", "bg-card", "text-muted-foreground", "size-4", "p-(--frame-padding)", "data-[side=bottom]:slide-in-from-top-2", "has-[>svg]:grid-cols-[auto_1fr]".replace("grid-cols-[auto_1fr]", "gap-x-3"), "[&_svg:not([class*='size-'])]:size-4", "dark:bg-input/30", "bg-foreground/10"]) {
      expect(classViolation(token), token).toBeUndefined();
    }
    expect(utilityOf("[&_svg:not([class*='size-'])]:size-4")).toBe("size-4");
    expect(utilityOf("data-[side=bottom]:z-50")).toBe("z-50");
  });
  it("finds classes in className, cn and cva, and every string in a part", () => {
    expect(classFindings("a.tsx", `const x = cn("z-50", flag && "bg-[#fff]"); const y = <p className={\`mt-2 \${a} shadow-2xl\`} />; const z = "not a class z-50";`).map((f) => f.token)).toEqual(["z-50", "bg-[#fff]", "shadow-2xl"]);
    expect(classFindings("components/ui/a.tsx", `const z = "z-50";`, true).map((f) => f.token)).toEqual(["z-50"]);
  });
  it("resets Tailwind's default colour, shadow, text-size and font namespaces, so a class that is not one of our tokens makes no CSS (closed form)", () => {
    const css = readFileSync(new URL("./shadcn.css", import.meta.url), "utf8");
    const theme = readFileSync(new URL("../../node_modules/tailwindcss/theme.css", import.meta.url), "utf8");
    const declared = new Set([...theme.matchAll(/^\s*--(color|shadow|inset-shadow|drop-shadow|text-shadow|text|font)-[\w-]+:/gm)].map((match) => match[1]));
    expect([...declared].length).toBeGreaterThan(3);
    for (const namespace of declared) expect(css, namespace).toMatch(new RegExp(`@theme \\{[^}]*--${namespace}-\\*: initial;`));
  });
  it("allows nothing without a reason", () => {
    for (const entry of classAllowList) { expect(entry.token.length).toBeGreaterThan(0); expect(entry.reason.trim().length, entry.token).toBeGreaterThan(10); }
  });
  it("finds no refused class in the page's source", () => {
    expect(sources.length).toBeGreaterThan(60);
    const findings = sources.flatMap((file) => classFindings(file, readFileSync(new URL(file, dir), "utf8"), file.startsWith("components/ui/")));
    expect(findings.map((f) => `${f.file}:${f.line} ${f.token} (${f.rule})`)).toEqual([]);
  });
});
