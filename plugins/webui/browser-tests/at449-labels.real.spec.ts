// AT-449 L-1: the room route and JSON CLI output use the page's approved labels from one catalog.
import {expect, test} from "./csp-test";
import {roomSettings} from "./catalog-surfaces";
import {PolishRoom} from "./pagepolish-fixture";

test.skip(process.platform !== "linux", "the real-room gate uses a Linux abstract Unix socket");

let room: PolishRoom;

test.beforeAll(async () => {
  test.setTimeout(240_000);
  room = new PolishRoom();
  await room.start();
});
test.afterAll(async () => { if (room) await room.stop(); });

type ConfigEntry = {key: string; label: string};
type ConfigDocument = {entries: ConfigEntry[]};

const expectedLabels = Object.fromEntries(roomSettings.map(([key, label]) => [key, label]));
const labels = (entries: ConfigEntry[]) => Object.fromEntries(entries.map(entry => [entry.key, entry.label]));

test("L-1 GET /v1/config and config show --json use the page labels", async ({}, info) => {
  test.skip(info.project.name !== "desktop", "one real-room catalog check is enough; labels do not depend on the viewport");
  const route = await room.operator(handle => room.coreCall<ConfigDocument>("GET", "/v1/config", undefined, handle));
  expect(route.status).toBe(200);
  const shown = JSON.parse(room.teamup("config", "show", "--json")) as {configuration: ConfigDocument};
  expect(labels(route.body.entries)).toEqual(expectedLabels);
  expect(labels(shown.configuration.entries)).toEqual(expectedLabels);
});
