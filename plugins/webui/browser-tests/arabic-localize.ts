import {readFileSync} from "node:fs";
type Catalog = Record<string, string>;

const readCatalog = (lang: "en" | "ar"): Catalog => JSON.parse(readFileSync(new URL(`../frontend/src/locales/${lang}.json`, import.meta.url), "utf8"));
let en: Catalog | undefined;
let ar: Catalog | undefined;
const catalogs = () => ({en: en ??= readCatalog("en"), ar: ar ??= readCatalog("ar")});
const escape = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
const interpolation = /{{\s*(\w+)\s*}}/g;
const templates = () => {
  const {en: source, ar: target} = catalogs();
  return Object.entries(source).filter(([key, value]) => target[key] && value.includes("{{")).map(([key, value]) => {
    const params = Array.from(value.matchAll(interpolation), match => match[1]);
    const pattern = escape(value).replace(/\\\{\\\{\s*\w+\s*\\\}\\\}/g, "(.+?)");
    return {pattern: new RegExp(`^${pattern}$`), params, target: target[key]};
  });
};
const alternatives = (name: string) => {
  const {en: source, ar: target} = catalogs();
  return [...new Set(Object.entries(source).filter(([key, value]) => value === name && target[key]).map(([key]) => target[key]))];
};
const translated = (name: string) => {
  const values = alternatives(name);
  for (const {pattern, params, target} of templates()) {
    const match = pattern.exec(name);
    if (match) values.push(target.replace(interpolation, (_, key) => match[params.indexOf(key) + 1] ?? ""));
  }
  return [...new Set(values)];
};
const regexTerm = (value: string) => escape(value).replace(/\\\{\\\{\s*\w+\s*\\\}\\\}/g, ".+?");
const exactRegexNames: Record<string, string[]> = {
  "^More(?:, update available)?$": ["More", "More, update available"],
  "^Settings(?:, update available)?$": ["Settings", "Settings, update available"],
};
const regexNames: Record<string, string[]> = {
  "^(Seen by|Sent)": ["Seen by", "Sent"],
  "Who has seen|Seen by": ["Who has seen this message", "Seen by"],
  "^Questions": ["Questions"],
  "Everyone in # global": ["Everyone in # global"],
  "^Usage: [0-9]+% highest$": ["Usage: {{percent}}% highest"],
  "^Used 2 tools": ["Used 2 tools"],
  "^Jump to latest": ["Jump to latest"],
  "^Asked": ["Asked"],
  "Create agent": ["Create agent"],
  "^(Edit channel|Channel details)$": ["Edit channel", "Channel details"],
};

function localize(name: string | RegExp) {
  if (name instanceof RegExp) {
    const exactNames = exactRegexNames[name.source];
    if (exactNames) {
      const terms = exactNames.flatMap(value => translated(value)).map(escape);
      return new RegExp(`^(?:${terms.join("|")})$`);
    }
    if (name.source === "^Model: ") {
      const values = translated("Model");
      return new RegExp(`^(?:${values.map(escape).join("|")}): `);
    }
    const names = regexNames[name.source];
    if (!names) return name;
    const terms = names.flatMap(value => {
      const values = translated(value);
      return (values.length ? values : [value]).map(regexTerm);
    });
    return new RegExp(`(?:${terms.join("|")})`);
  }
  const values = translated(name);
  if (!values.length) return name;
  const unique = [...new Set(values)];
  return unique.length === 1 ? unique[0] : new RegExp(`^(?:${unique.map(escape).join("|")})$`);
}

const targets = new WeakMap<object, object>();

/** Keeps the catalog-surface fixture's English intent while locating the Arabic rendering. */
export function arabicPage<T extends object>(target: T): T {
  const proxy = new Proxy(target, {get(object, prop) {
    const value = Reflect.get(object, prop);
    if (typeof value !== "function") return value;
    return (...args: unknown[]) => {
      const mutable = args as Array<any>;
      if (prop === "getByRole" && mutable[1]?.name !== undefined) mutable[1] = {...mutable[1], name: localize(mutable[1].name)};
      if ((prop === "getByLabel" || prop === "getByText") && mutable[0] !== undefined) mutable[0] = localize(mutable[0]);
      if (prop === "filter" && mutable[0]?.has) mutable[0] = {...mutable[0], has: targets.get(mutable[0].has) ?? mutable[0].has};
      const result = value.apply(object, mutable);
      return ["getByRole", "getByLabel", "getByText", "locator", "first", "last", "nth", "filter"].includes(String(prop)) ? arabicPage(result) : result;
    };
  }});
  targets.set(proxy, target);
  return proxy;
}
