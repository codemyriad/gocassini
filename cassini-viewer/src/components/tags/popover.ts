// Keyboard and pointer rules shared by the tag popovers.

// Arrow keys wrap. Left and Right only move in a grid (columns > 1), so they
// keep moving the caret in a text field.
export function stepIndex(index: number, key: string, count: number, columns = 1): number | null {
  const steps: Record<string, number> =
    columns > 1
      ? { ArrowDown: columns, ArrowUp: -columns, ArrowRight: 1, ArrowLeft: -1 }
      : { ArrowDown: 1, ArrowUp: -1 };
  const step = steps[key];
  if (step === undefined || count === 0) {
    return null;
  }
  return (((index + step) % count) + count) % count;
}

// composedPath, because inside Nextcloud's shadow root a window listener sees
// the shadow host as the target of every click.
export function isOutside(event: Event, ...inside: (Element | null | undefined)[]): boolean {
  const path = event.composedPath();
  return !inside.some((element) => element && path.includes(element));
}

type PopoverOptions = { anchor: HTMLElement | null; close: () => void; fitTo?: HTMLElement | null };

// Pins a popover under its anchor — above it when there is no room below —
// inside the viewport, so no screen positions a popover itself. It closes on
// Esc, on a click outside, and when focus moves to something else; a click on
// the anchor is left to the anchor, which toggles it. Focus lost with the
// popover goes back to the anchor. The anchor counts as part of the popover
// for the keyboard: an Esc pressed on it closes the popover and goes no
// further, and focus that leaves it for something else closes the popover too.
export function popover(node: HTMLElement, options: PopoverOptions) {
  let { anchor, close, fitTo } = options;
  const place = () => {
    if (!anchor) {
      return;
    }
    node.style.position = "fixed";
    const box = anchor.getBoundingClientRect();
    const gap = 4;
    const bounds = fitTo?.getBoundingClientRect();
    const upper = Math.max(0, bounds?.top ?? 0) + gap;
    const lower = Math.min(window.innerHeight, bounds?.bottom ?? window.innerHeight) - gap;
    if (fitTo !== undefined) node.style.maxHeight = `${Math.max(0, lower - upper)}px`;
    const height = node.offsetHeight;
    const below = box.bottom + gap;
    const above = box.top - height - gap;
    const preferred = below + height <= lower || above < upper ? below : above;
    const top = Math.max(upper, Math.min(preferred, lower - height));
    const width = node.offsetWidth;
    const minLeft = Math.max(0, bounds?.left ?? 0) + gap;
    const maxRight = Math.min(window.innerWidth, bounds?.right ?? window.innerWidth) - gap;
    const start = box.left + width <= maxRight ? box.left : box.right - width;
    const left = Math.max(minLeft, Math.min(start, maxRight - width));
    node.style.top = `${top}px`;
    node.style.left = `${left}px`;
    const placed = node.getBoundingClientRect();
    node.style.top = `${2 * top - placed.top}px`;
    node.style.left = `${2 * left - placed.left}px`;
  };
  const onPointerdown = (event: PointerEvent) => isOutside(event, node, anchor) && close();
  // Stopped here, so a popover inside another closes alone.
  const onKeydown = (event: KeyboardEvent) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      anchor?.focus();
      close();
    }
  };
  // Focus that left the anchor itself is on its way to another control, and
  // is not called back to the anchor when the popover goes.
  let movingOn = false;
  // Not when focus leaves for nowhere, as it does when the window loses it.
  const onFocusout = (event: FocusEvent) => {
    const next = event.relatedTarget;
    if (next instanceof Node && !node.contains(next) && !anchor?.contains(next)) {
      movingOn = event.currentTarget === anchor;
      close();
      setTimeout(() => (movingOn = false));
    }
  };
  const listen = (element: HTMLElement | null) => {
    element?.addEventListener("keydown", onKeydown);
    element?.addEventListener("focusout", onFocusout);
  };
  const unlisten = (element: HTMLElement | null) => {
    element?.removeEventListener("keydown", onKeydown);
    element?.removeEventListener("focusout", onFocusout);
  };
  const observer = new ResizeObserver(place);
  observer.observe(node);
  if (fitTo) observer.observe(fitTo);
  place();
  window.addEventListener("resize", place);
  window.addEventListener("scroll", place, true);
  window.addEventListener("pointerdown", onPointerdown);
  listen(node);
  listen(anchor);
  return {
    update(next: PopoverOptions) {
      if (next.anchor !== anchor) {
        unlisten(anchor);
        listen(next.anchor);
      }
      if (next.fitTo !== fitTo) {
        if (fitTo) observer.unobserve(fitTo);
        if (next.fitTo) observer.observe(next.fitTo);
      }
      ({ anchor, close, fitTo } = next);
      place();
    },
    destroy() {
      observer.disconnect();
      unlisten(anchor);
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
      window.removeEventListener("pointerdown", onPointerdown);
      const scope = anchor?.getRootNode() as Document | ShadowRoot | undefined;
      const active = scope?.activeElement;
      if (!movingOn && anchor?.isConnected && (!active || active === document.body || node.contains(active))) {
        anchor.focus();
      }
    },
  };
}
