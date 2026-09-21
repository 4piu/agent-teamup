import {StrictMode} from "react";
import {createRoot} from "react-dom/client";
import {App} from "./app";
import {createBrowserTransport, establishBrowserSession, RoomController} from "./state";
import {browserURL} from "./transport";

async function main() {
  const browserSession = await establishBrowserSession();
  // This launcher-local stream stays up across temporary core outages, so an
  // open browser never looks like a closed tab while room reconnect proceeds.
  const presence = new EventSource(browserURL("/browser-presence"));
  const controller = new RoomController(createBrowserTransport(browserSession));
  const root = document.getElementById("root");
  if (!root) throw new Error("The Teamup page is incomplete.");
  createRoot(root).render(<StrictMode><App controller={controller} /></StrictMode>);
  window.addEventListener("pagehide", () => {
    presence.close();
    controller.stop();
  }, {once: true});
  await controller.start();
}

void main().catch((error: unknown) => {
  const root = document.getElementById("root");
  if (root) {
    const main = document.createElement("main");
    main.className = "fatal";
    const heading = document.createElement("h1");
    heading.textContent = "Teamup could not connect";
    const detail = document.createElement("p");
    detail.textContent = error instanceof Error ? error.message : "The local room client could not start.";
    main.append(heading, detail);
    root.replaceChildren(main);
  }
});
