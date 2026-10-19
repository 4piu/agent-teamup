import {createRoot} from "react-dom/client";
import {Combobox} from "@base-ui/react/combobox";

// Plain string items: no groups, no custom item component, no controlled state. ?items=N changes the count and
// ?static=1 renders the items as static children instead of the render function.
const query = new URLSearchParams(location.search);
const count = Number(query.get("items") ?? 60);
const items = Array.from({length: count}, (_, index) => `Item ${String(index + 1).padStart(2, "0")}`);

function Repro() {
  return <main>
    <h1>Base UI Combobox retention repro</h1>
    <button id="neutral" type="button">Neutral control (focus parks here)</button>
    <Combobox.Root items={items}>
      <Combobox.Input id="input" aria-label="Item" placeholder="Search items" />
      <Combobox.Portal>
        <Combobox.Positioner>
          <Combobox.Popup>
            <Combobox.Empty>No results</Combobox.Empty>
            <Combobox.List>
              {query.has("static")
                ? items.map((item) => <Combobox.Item key={item} value={item}>{item}</Combobox.Item>)
                : (item: string) => <Combobox.Item key={item} value={item}>{item}</Combobox.Item>}
            </Combobox.List>
          </Combobox.Popup>
        </Combobox.Positioner>
      </Combobox.Portal>
    </Combobox.Root>
  </main>;
}
createRoot(document.getElementById("root")!).render(<Repro />);
