import hljs from "highlight.js/lib/core";
import go from "highlight.js/lib/languages/go";
import typescript from "highlight.js/lib/languages/typescript";
import javascript from "highlight.js/lib/languages/javascript";
import python from "highlight.js/lib/languages/python";
import ruby from "highlight.js/lib/languages/ruby";
import rust from "highlight.js/lib/languages/rust";
import java from "highlight.js/lib/languages/java";
import kotlin from "highlight.js/lib/languages/kotlin";
import swift from "highlight.js/lib/languages/swift";
import c from "highlight.js/lib/languages/c";
import cpp from "highlight.js/lib/languages/cpp";
import csharp from "highlight.js/lib/languages/csharp";
import php from "highlight.js/lib/languages/php";
import bash from "highlight.js/lib/languages/bash";
import powershell from "highlight.js/lib/languages/powershell";
import sql from "highlight.js/lib/languages/sql";
import json from "highlight.js/lib/languages/json";
import yaml from "highlight.js/lib/languages/yaml";
import ini from "highlight.js/lib/languages/ini";
import xml from "highlight.js/lib/languages/xml";
import css from "highlight.js/lib/languages/css";
import scss from "highlight.js/lib/languages/scss";
import diff from "highlight.js/lib/languages/diff";
import markdown from "highlight.js/lib/languages/markdown";
import dockerfile from "highlight.js/lib/languages/dockerfile";
import makefile from "highlight.js/lib/languages/makefile";
import lua from "highlight.js/lib/languages/lua";
import r from "highlight.js/lib/languages/r";

const languages = {
  go, typescript, javascript, python, ruby, rust, java, kotlin, swift, c, cpp, csharp, php, bash,
  powershell, sql, json, yaml, ini, xml, css, scss, diff, markdown, dockerfile, makefile, lua, r,
};

let registered = false;
export function highlightFile(text: string, language: string): string {
  if (!registered) {
    for (const [name, grammar] of Object.entries(languages)) hljs.registerLanguage(name, grammar);
    registered = true;
  }
  return hljs.highlight(text, {language, ignoreIllegals: true}).value;
}
