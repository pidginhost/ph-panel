/**
 * Radix keeps a closed dialog mounted while its exit animation runs, and jsdom
 * has no animations. This reports one for closed elements, so a test can read
 * a dialog as it closes. Call the returned function to undo it.
 */
export function fakeExitAnimation(): () => void {
  const real = window.getComputedStyle;
  window.getComputedStyle = (el: Element, pseudo?: string | null) => {
    const style = real.call(window, el, pseudo);
    const name = el.getAttribute("data-state") === "closed" ? "exit" : "enter";
    return new Proxy(style, {
      get(target, prop) {
        if (prop === "animationName") return name;
        const value = Reflect.get(target, prop);
        return typeof value === "function" ? value.bind(target) : value;
      },
    });
  };
  return () => {
    window.getComputedStyle = real;
  };
}
