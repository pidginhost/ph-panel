/**
 * visibleText writes out the characters of a file name that nobody can see or
 * that reorder the text around them, so that one name cannot pass for another.
 */
export function visibleText(text: string): string {
  return text.replace(/(?! )[\p{C}\p{Z}]/gu, (char) => {
    const code = char.codePointAt(0)!.toString(16);
    return code.length > 4 ? `\\u{${code}}` : `\\u${code.padStart(4, "0")}`;
  });
}
