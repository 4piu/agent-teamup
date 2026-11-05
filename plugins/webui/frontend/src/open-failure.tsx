import {useState} from "react";
import {Button} from "./ui";

/** What a failed open of a message says, with Retry, next to the control the person used (JUMPTO B-3). */
export const openFailureText = "Couldn't open the message.";

/** Runs an open; a failure shows `openFailureText` with Retry, which repeats the whole open. */
export function useOpenFailure(): {failed: boolean; run: (open: () => unknown) => void; clear: () => void; retry: React.ReactNode} {
  const [open, setOpen] = useState<() => unknown>();
  const run = (action: () => unknown) => {
    setOpen(undefined);
    Promise.resolve().then(action).catch(() => setOpen(() => action));
  };
  return {failed: open !== undefined, run, clear: () => setOpen(undefined), retry: open ? <><span role="alert">{openFailureText}</span> <Button variant="ghost" type="button" className="open-failure-retry" onClick={() => run(open)}>Retry</Button></> : null};
}
