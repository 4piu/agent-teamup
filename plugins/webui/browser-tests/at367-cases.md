# AT-367 image-viewer touch cases

- B-1 / IV-1, IV-2, IV-5 — On a Chromium phone, open an image and send a real two-finger touch sequence. Pinching to twice the distance doubles the image scale while the image point under the fingers' off-centre midpoint stays under it. Moving both fingers together pans by the same amount, and the page viewport stays at scale 1.
- B-2 / IV-1, IV-2, IV-5 — Repeat the real two-finger pinch and pan in WebKit. A cancelable Safari `gesturestart` over the open viewer is prevented, and the page viewport stays at scale 1.
- B-3 / IV-3 — A real one-finger drag pans the image. During a two-finger gesture, lifting one finger does not change the transform; the remaining finger then continues the pan from that exact view without a jump.
- B-3 / IV-4 — Two real taps within 300 ms and 24 px change fit to 2 x fit with the tapped image point centred; a second double tap returns to fit.
- B-3 / IV-5 — While the viewer is open, a real pinch never zooms the page. After it closes, the same browser pinch is no longer owned by the viewer and the page zooms normally; the Safari gesture listener is also gone.
- B-3 / existing paths — Keep the existing keyboard, mouse, fit, focus-return, download and control-visibility cases current for images opened from a message, Room attachments and Channel attachments.
- B-3 / screen checks — On the image message, Room attachments, channel-details/Channel attachments and open viewer screens, run the existing layout-bounds checks at 1440, 900 and 390 px and the existing accessibility scan at 1440 and 390 px.

The focused run uses Chromium and WebKit touch emulation. The screenshot catalog is not a gate.
