// Sends one step (JS body; `s` is the driver state) to repl.mjs and prints the result. Reads the body from stdin.
// Usage (inside ns.sh): node say.mjs <control-port> < step.js
let body = "";
for await (const chunk of process.stdin) body += chunk;
const response = await fetch(`http://127.0.0.1:${process.argv[2] ?? 4501}/`, {method: "POST", body});
console.log(await response.text());
