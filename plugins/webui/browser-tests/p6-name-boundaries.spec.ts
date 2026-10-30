import { expect, test } from "@playwright/test";
import { p6Fixture, openP6Add, mock } from "./p6-fixture";
// D-R8 (dev-notes 121eedc): count Unicode code points, not UTF-8 bytes
// or UTF-16 code units. This is a wire/caller check, not room admission proof.
test.afterEach(async ({ request }) => { await request.post(`${mock}/test/reset`); });
const refusal = "Names must be 1–64 characters with no control characters.";
const cases = [
    { label: "one character", value: "A", valid: true },
    { label: "64 ASCII", value: "a".repeat(64), valid: true },
    { label: "64 accented characters", value: "é".repeat(64), valid: true },
    { label: "64 astral characters", value: "😀".repeat(64), valid: true },
    { label: "65 ASCII", value: "a".repeat(65), valid: false },
    { label: "65 accented characters", value: "é".repeat(65), valid: false },
    { label: "65 astral characters", value: "😀".repeat(65), valid: false },
    { label: "embedded control", value: "agent\u0001name", valid: false }
];
for (const mode of ["create", "add_existing"] as const)
    for (const entry of cases)
        test(`P6 D-R8: ${mode} ${entry.label}`, async ({ page }) => {
            const fixture = await p6Fixture(page), dialog = await openP6Add(page);
            if (mode === "add_existing") {
                await dialog.getByRole("combobox", { name: "Add", exact: true }).selectOption(mode);
                await dialog.getByRole("combobox", { name: "Conversation", exact: true }).selectOption("existing-1");
            }
            else
                await expect(dialog.getByRole("combobox", { name: "Model", exact: true })).toHaveValue("model-a");
            const name = dialog.getByRole("textbox", { name: "Name", exact: true }), primary = dialog.getByRole("button", { name: mode === "create" ? "Create" : "Add", exact: true });
            await name.fill(entry.value);
            await expect(name).toBeEditable();
            if (entry.valid) {
                // Alice msg_cssx9pe9da8tmwqrr3dsq0hn44: absent and false mean not invalid.
                await expect(name).not.toHaveAttribute("aria-invalid", "true");
                await expect(primary).toBeEnabled();
                await primary.click();
                await expect.poll(() => fixture.posts.length).toBe(1);
                expect(fixture.posts[0].args.display_name).toBe(entry.value);
            }
            else {
                await expect(name).toHaveAttribute("aria-invalid", "true");
                await expect(primary).toBeDisabled();
                await expect(name).toHaveAttribute("title", refusal);
                await expect(dialog.locator(".disabled-reason", { has: primary })).toHaveAttribute("title", refusal);
                expect(fixture.posts).toEqual([]);
            }
        });
