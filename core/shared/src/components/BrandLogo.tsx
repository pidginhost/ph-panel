type Props = { url: string; preview?: string; label: string; className?: string };

// Only the server can supply a frame for a saved HTTPS logo. Never send
// authentication headers or a referrer to a configured image host.
export function BrandLogo({ url, preview, label, className = "" }: Props) {
  const size = "max-w-full rounded bg-white " + className;
  if (preview && /^\/api\/branding\/logo\/[a-f0-9-]{36}\/[a-f0-9]{64}$/.test(preview)) {
    return (
      <span role="img" aria-label={label} className={`inline-block w-28 p-0.5 ${size}`}>
        <iframe title={label} src={preview} loading="lazy" sandbox="" tabIndex={-1} aria-hidden="true"
          referrerPolicy="no-referrer" className="block h-full w-full border-0" />
      </span>
    );
  }
  return <img src={url} alt={label} referrerPolicy="no-referrer" className={`w-auto object-contain ${size}`} />;
}
