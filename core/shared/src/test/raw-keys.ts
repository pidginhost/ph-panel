// i18next prints the key itself when a translation is missing.
const RAW_KEY = /^[a-z]+[A-Za-z]*\.[A-Za-z0-9_.]+$/;

/**
 * Texts and labels under root that look like an untranslated key. `allow`
 * lists real data of the same shape, such as host names and event names.
 */
export function rawKeys(allow: string[] = [], root: Element = document.body): string[] {
  const found: string[] = [];
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) found.push(node.textContent ?? "");
  for (const el of root.querySelectorAll("[aria-label],[placeholder],[title],[alt]")) {
    for (const attr of ["aria-label", "placeholder", "title", "alt"]) found.push(el.getAttribute(attr) ?? "");
  }
  return found.map((text) => text.trim()).filter((text) => RAW_KEY.test(text) && !allow.includes(text));
}
