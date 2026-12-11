import {accentPresets, accentTokens, type AccentID} from "./accent-presets";
import {channels} from "./color";

export const pageIconSize = 64;
export const touchIconSize = 180;

type IconContext = Pick<CanvasRenderingContext2D,
  "arc" | "beginPath" | "clearRect" | "fill" | "fillRect" | "fillStyle" |
  "lineWidth" | "restore" | "roundRect" | "save" | "scale" | "stroke" | "strokeStyle" | "translate">;

export function drawPageIcon(context: IconContext, accent: AccentID, unread: boolean, touch = false): void {
  const preset = accentPresets.find(preset => preset.id === accent)!;
  const tile = channels(accentTokens(preset, "light")["--primary"]).map(Math.round);
  const size = touch ? touchIconSize : pageIconSize;
  context.clearRect(0, 0, size, size);
  context.save();
  context.fillStyle = `rgb(${tile.join(", ")})`;
  if (touch) {
    context.fillRect(0, 0, size, size);
    // Map the 4–60 unit area of the mark to the full home screen icon.
    context.scale(size / 56, size / 56);
    context.translate(-4, -4);
  } else {
    context.beginPath();
    context.roundRect(2, 2, 60, 60, 14);
    context.fill();
  }

  const circle = (x: number, y: number, radius: number) => {
    context.beginPath();
    context.arc(x, y, radius, 0, Math.PI * 2);
  };
  context.strokeStyle = context.fillStyle = "#FFFFFF";
  context.lineWidth = 6;
  circle(32, 34, 11);
  context.stroke();
  for (const [x, y] of [[32, 12], [13, 45], [51, 45]]) {
    circle(x, y, 5.5);
    context.fill();
  }
  if (unread) {
    context.fillStyle = "#E5383B";
    context.lineWidth = 3.5;
    circle(52, 12, 10.5);
    context.fill();
    context.stroke();
  }
  context.restore();
}

/** Update the head link while signed in, keeping the launcher-local URL for pairing. */
export function pageIcon(link: HTMLLinkElement) {
  const staticHref = link.getAttribute("href")!;
  let drawnAccent: AccentID | undefined;
  let drawnUnread = false;
  return (accent: AccentID | undefined, unreadTotal = 0) => {
    if (accent === undefined) {
      if (drawnAccent !== undefined) link.setAttribute("href", staticHref);
      drawnAccent = undefined;
      return;
    }
    const unread = unreadTotal > 0;
    if (accent === drawnAccent && unread === drawnUnread) return;

    const canvas = link.ownerDocument.createElement("canvas");
    canvas.width = canvas.height = pageIconSize;
    const context = canvas.getContext("2d");
    if (!context) return;
    drawPageIcon(context, accent, unread);
    link.href = canvas.toDataURL("image/png");
    drawnAccent = accent;
    drawnUnread = unread;
  };
}
