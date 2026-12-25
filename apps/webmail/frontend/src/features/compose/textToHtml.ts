// textToHtml turns a plain-text body into the paragraphs and line breaks the
// editor would write for it.
export function textToHtml(text: string): string {
  if (text.trim() === "") return "";
  const doc = document.implementation.createHTMLDocument("");
  for (const block of text.replace(/\r\n?/g, "\n").split(/\n{2,}/)) {
    const p = doc.createElement("p");
    block.split("\n").forEach((line, i) => {
      if (i > 0) p.append(doc.createElement("br"));
      p.append(line);
    });
    doc.body.append(p);
  }
  return doc.body.innerHTML;
}
