import type {Locator} from "./csp-test";

export type AttachmentRowAction = "Download" | "Go to message" | "Delete";

/** Use the row action as it is presented at the current viewport. */
export async function attachmentRowAction(row: Locator, fileName: string, action: AttachmentRowAction) {
  if (row.page().viewportSize()!.width <= 640) {
    await row.getByRole("button", {name: `Actions for ${fileName}`, exact: true}).click();
    return row.page().getByRole("menuitem", {name: action, exact: true});
  }
  if (action === "Download") {
    return row.getByRole("link", {name: `Download ${fileName}`, exact: true})
      .or(row.getByRole("button", {name: `Download ${fileName}`, exact: true}));
  }
  if (action === "Go to message") return row.getByRole("button", {name: "Show message", exact: true});
  return row.getByRole("button", {name: `Remove attachment ${fileName}`, exact: true});
}
