import { useEffect, useRef } from "react";

/** Closes a popover on an outside mousedown or Escape. Attach the returned ref
 *  to the element that holds both the trigger and the popover. */
export function useDismissablePopover<T extends HTMLElement>(
  open: boolean,
  setOpen: (open: boolean) => void,
) {
  const rootRef = useRef<T>(null);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node))
        setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open, setOpen]);
  return rootRef;
}
