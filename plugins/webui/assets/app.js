(() => {
  "use strict";
  const status = document.getElementById("status");
  const summary = document.getElementById("summary");
  const secret = window.location.hash.slice(1);
  window.history.replaceState(null, "", window.location.pathname);

  async function start() {
    const response = secret
      ? await fetch("/bootstrap", {
          method: "POST",
          credentials: "same-origin",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify({secret})
        })
      : await fetch("/browser-session", {credentials: "same-origin"});
    if (!response.ok) throw new Error(secret
      ? "The launch link is invalid or already used."
      : "This tab is not connected to an active Teamup launch.");
    await response.json(); // CSRF remains in this page's memory for later mutations.
    const snapshotResponse = await fetch("/api/v1/snapshot", {credentials: "same-origin"});
    if (!snapshotResponse.ok) throw new Error("The project room is unavailable.");
    const snapshot = await snapshotResponse.json();
    summary.textContent = JSON.stringify(snapshot, null, 2);
    const cursor = Number(snapshot.through_sequence || 0);
    const events = new EventSource(`/api/v1/events?after_sequence=${encodeURIComponent(cursor)}`);
    events.onopen = () => { status.textContent = "Connected."; };
    events.onerror = () => { status.textContent = "Disconnected; waiting for the room…"; };
  }

  start().catch((error) => {
    status.textContent = error instanceof Error ? error.message : "Could not open Teamup.";
  });
})();
