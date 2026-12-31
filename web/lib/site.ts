// Build-time configuration (NEXT_PUBLIC_*) in one place.

export const siteName = process.env["NEXT_PUBLIC_SITE_NAME"] || "CloudPing";
export const repoUrl = process.env["NEXT_PUBLIC_GITHUB_REPO"] || "";
export const repoOwner = process.env["NEXT_PUBLIC_REPO_OWNER"] || "";
export const repoName = process.env["NEXT_PUBLIC_REPO_NAME"] || "";
export const routeQueryEnabled = process.env["NEXT_PUBLIC_ENABLE_ROUTE_QUERY"] === "true";

