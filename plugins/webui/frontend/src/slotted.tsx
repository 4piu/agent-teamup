import type {ReactNode} from "react";
import {t as plainT} from "./i18n";

const mark = "\u0001";

/**
 * One catalog sentence with a React element in it (a `<time>`, a link) where a string cannot go: the text is
 * produced whole with the slot's value as a marker, and split only at that marker, so the catalog owns the word order.
 */
export function slotted(key: string, values: Record<string, unknown>, slot: string, node: ReactNode): ReactNode {
  const [before = "", after = ""] = String(plainT(key, {...values, [slot]: mark})).split(mark);
  return <>{before}{node}{after}</>;
}
