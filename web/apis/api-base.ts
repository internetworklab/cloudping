export function getApiEndpoint(): string {
  const configured = (process.env.NEXT_PUBLIC_API_ENDPOINT || "/api").replace(/\/+$/, "");
  if (!configured || configured === "/api" || configured.endsWith("/api")) return configured || "/api";
  return `${configured}/api`;
}
