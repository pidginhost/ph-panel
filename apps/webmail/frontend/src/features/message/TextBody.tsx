// Plain-text mail body renderer.
//
// We keep newlines and whitespace exactly as received via `whitespace-pre-wrap`
// but render with a sans-serif stack so plain-text mail still matches the
// surrounding UI typography. The container is a `<pre>` so screen readers
// know the content is verbatim text.

export function TextBody({ text }: { text: string }) {
  return (
    <pre className="wm-body-wrap w-full min-w-0 whitespace-pre-wrap p-4 text-sm font-sans leading-relaxed text-foreground/90">
      {text}
    </pre>
  );
}
